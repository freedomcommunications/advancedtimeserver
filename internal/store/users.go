package store

import (
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"regexp"
	"sort"
	"time"
)

// Roles: an admin can use the web admin pages; an installer can only enter
// their login on a device to register it (for people helping set things up).
const (
	RoleAdmin     = "admin"
	RoleInstaller = "installer"
)

type UserInfo struct {
	Username  string    `json:"username"`
	Role      string    `json:"role"`
	Created   time.Time `json:"created"`
	LastLogin time.Time `json:"last_login"`
}

var validUser = regexp.MustCompile(`^[A-Za-z0-9._@-]{2,64}$`)

// migrateUsersLocked turns the single pre-v0.5 admin into the user list.
func (s *Store) migrateUsersLocked() {
	if s.st.Admin != nil {
		a := *s.st.Admin
		if a.Role == "" {
			a.Role = RoleAdmin
		}
		if s.userLocked(a.Username) == nil {
			s.st.Users = append(s.st.Users, &a)
		}
		s.st.Admin = nil
	}
	for _, u := range s.st.Users {
		if u.Role == "" {
			u.Role = RoleAdmin
		}
	}
}

func (s *Store) userLocked(name string) *Admin {
	for _, u := range s.st.Users {
		if u.Username == name {
			return u
		}
	}
	return nil
}

func (s *Store) HasAdmin() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, u := range s.st.Users {
		if u.Role == RoleAdmin {
			return true
		}
	}
	return false
}

func (s *Store) Users() []UserInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]UserInfo, 0, len(s.st.Users))
	for _, u := range s.st.Users {
		out = append(out, UserInfo{u.Username, u.Role, u.Created, u.LastLogin})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Username < out[j].Username })
	return out
}

func newHash(pw string) (salt, hash string, err error) {
	if len(pw) < 8 {
		return "", "", errors.New("password must be at least 8 characters")
	}
	sb := randBytes(16)
	return hex.EncodeToString(sb), hex.EncodeToString(hashPw(pw, sb)), nil
}

// AddUser creates a user. role is RoleAdmin or RoleInstaller.
func (s *Store) AddUser(name, pw, role string) error {
	if !validUser.MatchString(name) {
		return errors.New("username: 2–64 letters, digits, . _ @ -")
	}
	if role != RoleAdmin && role != RoleInstaller {
		return errors.New("role must be admin or installer")
	}
	salt, hash, err := newHash(pw)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.userLocked(name) != nil {
		s.mu.Unlock()
		return errors.New("that username already exists")
	}
	s.st.Users = append(s.st.Users, &Admin{Username: name, Salt: salt, Hash: hash, Role: role, Created: time.Now()})
	s.mu.Unlock()
	return s.Save()
}

// SetAdmin creates or resets an admin-role user (used by "advntpd set-admin").
func (s *Store) SetAdmin(name, pw string) error {
	s.mu.RLock()
	exists := s.userLocked(name) != nil
	s.mu.RUnlock()
	if !exists {
		return s.AddUser(name, pw, RoleAdmin)
	}
	if err := s.SetPassword(name, pw); err != nil {
		return err
	}
	s.mu.Lock()
	s.userLocked(name).Role = RoleAdmin
	s.mu.Unlock()
	return s.Save()
}

func (s *Store) SetPassword(name, pw string) error {
	salt, hash, err := newHash(pw)
	if err != nil {
		return err
	}
	s.mu.Lock()
	u := s.userLocked(name)
	if u != nil {
		u.Salt, u.Hash = salt, hash
	}
	s.mu.Unlock()
	if u == nil {
		return errors.New("no such user")
	}
	return s.Save()
}

// DeleteUser removes a user; the last admin can't be removed.
func (s *Store) DeleteUser(name string) error {
	s.mu.Lock()
	idx, admins := -1, 0
	for i, u := range s.st.Users {
		if u.Username == name {
			idx = i
		}
		if u.Role == RoleAdmin {
			admins++
		}
	}
	if idx < 0 {
		s.mu.Unlock()
		return errors.New("no such user")
	}
	if s.st.Users[idx].Role == RoleAdmin && admins == 1 {
		s.mu.Unlock()
		return errors.New("you can't delete the last admin")
	}
	s.st.Users = append(s.st.Users[:idx], s.st.Users[idx+1:]...)
	s.mu.Unlock()
	return s.Save()
}

// CheckLogin verifies a username/password and returns the user's role.
// It always does the full password hash, so timing doesn't reveal which
// usernames exist.
func (s *Store) CheckLogin(name, pw string) (string, bool) {
	s.mu.RLock()
	u := s.userLocked(name)
	var salt, want []byte
	role := ""
	if u != nil {
		salt, _ = hex.DecodeString(u.Salt)
		want, _ = hex.DecodeString(u.Hash)
		role = u.Role
	} else {
		salt, want = make([]byte, 16), make([]byte, 32)
	}
	s.mu.RUnlock()
	got := hashPw(pw, salt)
	if subtle.ConstantTimeCompare(got, want) != 1 || u == nil {
		return "", false
	}
	s.mu.Lock()
	if u := s.userLocked(name); u != nil {
		u.LastLogin = time.Now()
		s.dirty = true
	}
	s.mu.Unlock()
	return role, true
}

// CheckAdmin is true for a valid login with the admin role.
func (s *Store) CheckAdmin(name, pw string) bool {
	role, ok := s.CheckLogin(name, pw)
	return ok && role == RoleAdmin
}

func (s *Store) UserRole(name string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if u := s.userLocked(name); u != nil {
		return u.Role
	}
	return ""
}
