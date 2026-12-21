// Package store persists the admin login, settings, master keys and clients
// to a JSON file (mode 0600).
package store

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/you/advntp/internal/keys"
	"github.com/you/advntp/internal/ntp"
)

// Admin is a user of the server: role "admin" (web admin pages) or
// "installer" (may only register devices).
type Admin struct {
	Username  string    `json:"username"`
	Salt      string    `json:"salt"`
	Hash      string    `json:"hash"`
	Role      string    `json:"role"`
	Created   time.Time `json:"created"`
	LastLogin time.Time `json:"last_login"`
}

// BlockedMAC is a hardware address that may not register.
type BlockedMAC struct {
	Name      string    `json:"name"` // device it came from
	ClientID  string    `json:"client_id"`
	BlockedAt time.Time `json:"blocked_at"`
}

type Settings struct {
	Source            string   `json:"source"` // internet | gps | local
	InternetServers   []string `json:"internet_servers"`
	GPSDAddr          string   `json:"gpsd_addr"`
	GPSFallback       bool     `json:"gps_fallback"`  // use internet when GPS has no fix
	GPSOffsetMs       float64  `json:"gps_offset_ms"` // manual correction for serial latency
	LocalStratum      int      `json:"local_stratum"`
	PollSeconds       int      `json:"poll_seconds"`
	DenyMode          string   `json:"deny_mode"` // drop | kod
	AllowRegistration bool     `json:"allow_registration"`
	AutoApproveAdmin  bool     `json:"auto_approve_admin"` // skip the Approve click (admin login was given)
	ServerName        string   `json:"server_name"`
	ClientClock24h    bool     `json:"client_clock_24h"` // clients show their clock in 24-hour time
}

// defaultServers: five NTS servers (authenticated) from four operators —
// Cloudflare, System76 (Virginia, Ohio), time.txryan.com and
// Netnod — so no single operator can outvote the rest, plus two plain
// servers as a fallback for networks that block NTS (TCP 4460). Chosen by
// testing from the US East Coast; some NTS servers (e.g. PTB) are filtered
// on the way and never answer there.
var defaultServers = []string{
	"nts:time.cloudflare.com", "nts:virginia.time.system76.com", "nts:ohio.time.system76.com",
	"nts:time.txryan.com", "nts:nts.netnod.se",
	"time.google.com", "1.pool.ntp.org",
}

// oldDefaultServers: the list before NTS; servers still using it unchanged
// move to the new default.
var oldDefaultServers = []string{"time.cloudflare.com", "time.google.com", "0.pool.ntp.org", "1.pool.ntp.org"}

func DefaultSettings() Settings {
	return Settings{
		Source:            "internet",
		InternetServers:   append([]string(nil), defaultServers...),
		GPSDAddr:          "127.0.0.1:2947",
		GPSFallback:       true,
		LocalStratum:      10,
		PollSeconds:       64,
		DenyMode:          "drop",
		AllowRegistration: true,
		ServerName:        "Advanced Time Server",
	}
}

// Master is a server master key. Client keys are derived from it.
type Master struct {
	Version   int       `json:"version"`
	Secret    string    `json:"secret"` // hex, 256 bits — never leaves the server
	Created   time.Time `json:"created"`
	Retired   bool      `json:"retired"`
	RetiredAt time.Time `json:"retired_at,omitempty"`
}

type state struct {
	Admin       *Admin                 `json:"admin,omitempty"` // pre-v0.5 single admin, migrated to Users
	Users       []*Admin               `json:"users"`
	BlockedMACs map[string]*BlockedMAC `json:"blocked_macs"`
	Settings    Settings               `json:"settings"`
	Masters     []*Master              `json:"masters"`
	Active      int                    `json:"active_master"`
	Clients     map[string]*Client     `json:"clients"`
	Alerts      *AlertConfig           `json:"alerts,omitempty"`
}

// AlertConfig: where notifications go and what triggers them.
type AlertConfig struct {
	// phone push through ntfy (ntfy.sh or your own ntfy server)
	NtfyURL   string `json:"ntfy_url"` // e.g. https://ntfy.sh/advntp-k3x9…
	NtfyToken string `json:"ntfy_token,omitempty"`
	// email
	EmailTo  string `json:"email_to"` // one or more, comma-separated
	SMTPHost string `json:"smtp_host"`
	SMTPPort int    `json:"smtp_port"`
	SMTPUser string `json:"smtp_user"`
	SMTPPass string `json:"smtp_pass,omitempty"`
	From     string `json:"from"`
	// rules
	Offline     bool    `json:"offline"`
	OfflineMin  int     `json:"offline_min"`
	Drift       bool    `json:"drift"`
	DriftMs     float64 `json:"drift_ms"`
	Unsynced    bool    `json:"unsynced"`
	UnsyncedMin int     `json:"unsynced_min"`
	GPSFix      bool    `json:"gps_fix"`
	GPSFixMin   int     `json:"gps_fix_min"`
	Pending     bool    `json:"pending"`
	Relay       bool    `json:"relay"`
	Recovered   bool    `json:"recovered"` // also say when it's back to normal
}

func DefaultAlerts() AlertConfig {
	return AlertConfig{SMTPPort: 587, Offline: true, OfflineMin: 10, Drift: true, DriftMs: 100,
		Unsynced: true, UnsyncedMin: 5, GPSFix: true, GPSFixMin: 5, Pending: true, Relay: true, Recovered: true}
}

func (s *Store) Alerts() AlertConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.st.Alerts == nil {
		return DefaultAlerts()
	}
	return *s.st.Alerts
}

func (s *Store) SetAlerts(a AlertConfig) error {
	s.mu.Lock()
	s.st.Alerts = &a
	s.mu.Unlock()
	return s.Save()
}

type Store struct {
	mu     sync.RWMutex
	path   string
	st     state
	byKey  map[uint32]*Client // key ID (current or old) → client
	cache  map[uint32][]byte  // derived key material
	dirty  bool
	frozen bool // a restore wrote state.json: never overwrite it again
}

func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{path: filepath.Join(dir, "state.json")}
	s.st = state{Settings: DefaultSettings(), Clients: map[string]*Client{}}
	b, err := os.ReadFile(s.path)
	if err == nil {
		if err := json.Unmarshal(b, &s.st); err != nil {
			return nil, err
		}
		if s.st.Clients == nil {
			s.st.Clients = map[string]*Client{}
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if s.st.BlockedMACs == nil {
		s.st.BlockedMACs = map[string]*BlockedMAC{}
	}
	s.migrateUsersLocked()
	if equalStrings(s.st.Settings.InternetServers, oldDefaultServers) {
		s.st.Settings.InternetServers = append([]string(nil), defaultServers...)
	}
	if n := s.st.Settings.ServerName; n == "Time Server" || n == "Advanced NTP Service" { // old defaults
		s.st.Settings.ServerName = DefaultSettings().ServerName
	}
	if len(s.st.Masters) == 0 {
		s.st.Masters = []*Master{{Version: 1, Secret: hex.EncodeToString(keys.NewMaster()), Created: time.Now()}}
		s.st.Active = 1
	}
	for _, c := range s.st.Clients {
		c.migrate()
	}
	s.reindexLocked()
	go s.flusher()
	return s, s.Save()
}

func (s *Store) Save() error {
	s.mu.RLock()
	if s.frozen {
		s.mu.RUnlock()
		return nil
	}
	b, err := json.MarshalIndent(s.st, "", "  ")
	s.mu.RUnlock()
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// flusher persists stats (last seen, counts) every 15s instead of per packet.
func (s *Store) flusher() {
	for range time.Tick(15 * time.Second) {
		s.mu.Lock()
		d := s.dirty
		s.dirty = false
		s.mu.Unlock()
		if d {
			_ = s.Save()
		}
	}
}

func hashPw(pw string, salt []byte) []byte {
	k, _ := pbkdf2.Key(sha256.New, pw, salt, 600_000, 32)
	return k
}

// ---------- settings ----------

func (s *Store) Settings() Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	st := s.st.Settings
	st.InternetServers = append([]string(nil), st.InternetServers...)
	return st
}

func (s *Store) SetSettings(n Settings) error {
	s.mu.Lock()
	s.st.Settings = n
	s.mu.Unlock()
	return s.Save()
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

// RandHex returns n random bytes as hex.
func RandHex(n int) string { return hex.EncodeToString(randBytes(n)) }

// ChronyKeyLine formats a key for /etc/chrony/chrony.keys.
func ChronyKeyLine(keyID uint32, kt ntp.KeyType, key []byte) string {
	return itoa(uint64(keyID)) + " " + string(kt) + " HEX:" + hex.EncodeToString(key)
}

func itoa(v uint64) string {
	if v == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	return string(b[i:])
}

// ---------- backup / restore ----------

// Snapshot returns the whole state as saved in state.json (for backups).
func (s *Store) Snapshot() ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return json.MarshalIndent(s.st, "", "  ")
}

// Freeze stops all further saves: used right before a restore replaces
// state.json and the server restarts into it.
func (s *Store) Freeze() {
	s.mu.Lock()
	s.frozen = true
	s.mu.Unlock()
}

// BackupSummary checks that b is a usable state.json and describes it.
func BackupSummary(b []byte) (clients, users int, err error) {
	var st state
	if err := json.Unmarshal(b, &st); err != nil {
		return 0, 0, errors.New("the backup's settings file is damaged")
	}
	if len(st.Masters) == 0 {
		return 0, 0, errors.New("the backup has no master keys")
	}
	admins := 0
	for _, u := range st.Users {
		if u.Role == RoleAdmin || u.Role == "" {
			admins++
		}
	}
	if st.Admin != nil {
		admins++
	}
	if admins == 0 {
		return 0, 0, errors.New("the backup has no admin login")
	}
	return len(st.Clients), len(st.Users), nil
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
