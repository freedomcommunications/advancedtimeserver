package store

import (
	"encoding/hex"
	"errors"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/you/advntp/internal/keys"
	"github.com/you/advntp/internal/ntp"
)

type Status string

const (
	Pending  Status = "pending"
	Approved Status = "approved"
	Blocked  Status = "blocked"
)

// KeySlot describes one key of a client. The key itself is not stored: it is
// derived from master key <Master> with generation <Gen>. Master 0 means a
// pre-v0.4 random key kept in Legacy until the device is re-keyed.
type KeySlot struct {
	KeyID  uint32      `json:"key_id"`
	Type   ntp.KeyType `json:"type"`
	Master int         `json:"master"`
	Gen    int         `json:"gen"`
	Issued time.Time   `json:"issued"`
	Legacy string      `json:"legacy_hex,omitempty"`
}

type Client struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Hostname   string    `json:"hostname"`
	OS         string    `json:"os"`
	Notes      string    `json:"notes"`
	Status     Status    `json:"status"`
	Manual     bool      `json:"manual"` // added by the admin (chrony, ntpd, routers…)
	RequestIP  string    `json:"request_ip"`
	CreatedAt  time.Time `json:"created_at"`
	ApprovedAt time.Time `json:"approved_at"`
	LastSeen   time.Time `json:"last_seen"`
	LastIP     string    `json:"last_ip"`
	Requests   uint64    `json:"requests"`

	MACs []string `json:"macs,omitempty"` // hardware addresses the device reported
	// Advanced Time Relay: the networks it may serve plain NTP to (chosen by
	// the admin from the ones it reports). Empty = all its local networks.
	RelayNets []string `json:"relay_nets,omitempty"`
	Report    *Report  `json:"report,omitempty"` // last health report (check-in)

	DevicePub string   `json:"device_pub,omitempty"` // one-time X25519 key for the first key delivery
	Delivered bool     `json:"delivered"`            // device has proven it holds Key
	Key       *KeySlot `json:"key,omitempty"`        // current key
	OldKey    *KeySlot `json:"old_key,omitempty"`    // previous key, accepted until the device switches
	Revoked   *KeySlot `json:"revoked,omitempty"`    // blocked device's last key: only signs the "blocked" notice
	Gen       int      `json:"gen"`

	// pre-v0.4 fields, migrated on load
	LegacyKeyID   uint32      `json:"key_id,omitempty"`
	LegacyKeyType ntp.KeyType `json:"key_type,omitempty"`
	LegacyKeyHex  string      `json:"key_hex,omitempty"`
}

// Report is what a device says about itself at each check-in.
type Report struct {
	At       time.Time `json:"at"`
	OffsetMs float64   `json:"offset_ms"` // server minus device clock, at LastSync
	DelayMs  float64   `json:"delay_ms"`
	Stratum  int       `json:"stratum"`
	LastSync time.Time `json:"last_sync"`
	Synced   bool      `json:"synced"`
	Mode     string    `json:"mode"` // system (owns the clock) | app | cli
	SetClock bool      `json:"set_clock"`
	Version  string    `json:"version"`
	OS       string    `json:"os"`
	Hostname string    `json:"hostname"`
	Error    string    `json:"error,omitempty"`

	// remote updates (v1.0.2+): what the client can do and how its last job went
	Caps         []string `json:"caps,omitempty"`          // "update", "reboot"
	UpdateJob    string   `json:"update_job,omitempty"`    // job the state below belongs to
	UpdateState  string   `json:"update_state,omitempty"`  // working | updated | failed | rebooting
	UpdateMsg    string   `json:"update_msg,omitempty"`    // e.g. "updated v1.0.1 → v1.0.2"
	RebootNeeded bool     `json:"reboot_needed,omitempty"` // updated, not rebooted yet

	Relay *RelayStats `json:"relay,omitempty"` // Advanced Time Relay: plain NTP it serves locally
}

// RelayStats is what an Advanced Time Relay reports about the plain NTP it
// serves to devices on its local network.
type RelayStats struct {
	Serving  bool     `json:"serving"`
	Synced   bool     `json:"synced"`
	Devices  int      `json:"devices"` // in the last 24 hours
	Requests uint64   `json:"requests"`
	Refused  uint64   `json:"refused"`            // from outside its local networks
	Networks []string `json:"networks,omitempty"` // all its local networks
	Served   []string `json:"served,omitempty"`   // the ones it serves
	Error    string   `json:"error,omitempty"`
}

// HasCap reports whether the client said it can do cap ("update", "reboot").
func (r *Report) HasCap(cap string) bool {
	if r == nil {
		return false
	}
	for _, c := range r.Caps {
		if c == cap {
			return true
		}
	}
	return false
}

var macRe = regexp.MustCompile(`^([0-9a-f]{2}:){5}[0-9a-f]{2}$`)

// NormalizeMACs lower-cases, validates and de-duplicates MAC addresses.
func NormalizeMACs(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range in {
		m = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(m), "-", ":"))
		if !macRe.MatchString(m) || m == "00:00:00:00:00:00" || seen[m] {
			continue
		}
		seen[m] = true
		out = append(out, m)
		if len(out) == 16 {
			break
		}
	}
	return out
}

func (c *Client) migrate() {
	switch c.Status {
	case "denied", "revoked":
		c.Status = Blocked
	}
	if c.LegacyKeyHex != "" && c.Key == nil && c.Status == Approved {
		kt := c.LegacyKeyType
		if !kt.Valid() {
			kt = ntp.SHA1
		}
		c.Key = &KeySlot{KeyID: c.LegacyKeyID, Type: kt, Master: 0, Legacy: c.LegacyKeyHex, Issued: c.ApprovedAt}
		c.Delivered = true
	}
	c.LegacyKeyID, c.LegacyKeyType, c.LegacyKeyHex = 0, "", ""
}

// ---------- indexes & derivation (caller holds the lock) ----------

func (s *Store) reindexLocked() {
	s.byKey = map[uint32]*Client{}
	s.cache = map[uint32][]byte{}
	for _, c := range s.st.Clients {
		if c.Status != Approved {
			continue
		}
		if c.Key != nil {
			s.byKey[c.Key.KeyID] = c
		}
		if c.OldKey != nil {
			s.byKey[c.OldKey.KeyID] = c
		}
	}
}

func (s *Store) masterLocked(v int) *Master {
	for _, m := range s.st.Masters {
		if m.Version == v {
			return m
		}
	}
	return nil
}

var errRetired = errors.New("key's master key is retired")

func (s *Store) deriveLocked(c *Client, k *KeySlot) ([]byte, error) {
	if b, ok := s.cache[k.KeyID]; ok {
		return b, nil
	}
	var b []byte
	var err error
	if k.Master == 0 {
		b, err = hex.DecodeString(k.Legacy)
	} else {
		m := s.masterLocked(k.Master)
		if m == nil || m.Retired {
			return nil, errRetired
		}
		sec, _ := hex.DecodeString(m.Secret)
		b, err = keys.DeriveClientKey(sec, c.ID, k.Gen, k.Type)
	}
	if err == nil {
		s.cache[k.KeyID] = b
	}
	return b, err
}

func (s *Store) newKeyIDLocked() uint32 {
	for {
		id := keys.RandomKeyID()
		if _, used := s.byKey[id]; used {
			continue
		}
		clash := false
		for _, c := range s.st.Clients {
			if (c.Key != nil && c.Key.KeyID == id) || (c.OldKey != nil && c.OldKey.KeyID == id) {
				clash = true
				break
			}
		}
		if !clash {
			return id
		}
	}
}

// issueLocked gives c a new key from the active master. keepOld leaves the
// key the device is currently using valid until it switches to the new one.
func (s *Store) issueLocked(c *Client, kt ntp.KeyType, keepOld bool) {
	if !kt.Valid() {
		kt = ntp.AES256
	}
	inUse := c.Key
	if c.OldKey != nil { // a previous new key was never picked up: the device still uses OldKey
		inUse = c.OldKey
	} else if !c.Delivered {
		inUse = nil
	}
	c.Gen++
	c.Key = &KeySlot{KeyID: s.newKeyIDLocked(), Type: kt, Master: s.st.Active, Gen: c.Gen, Issued: time.Now()}
	c.OldKey = nil
	if keepOld && inUse != nil {
		c.OldKey = inUse
	}
	c.Delivered = false
	s.reindexLocked()
}

// ---------- clients ----------

func (s *Store) Clients() []Client {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Client, 0, len(s.st.Clients))
	for _, c := range s.st.Clients {
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out
}

func (s *Store) Get(id string) (Client, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, ok := s.st.Clients[id]
	if !ok {
		return Client{}, false
	}
	return *c, true
}

func (s *Store) PendingCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := 0
	for _, c := range s.st.Clients {
		if c.Status == Pending {
			n++
		}
	}
	return n
}

// BlockedMAC reports whether any of macs is on the blocklist.
func (s *Store) IsBlockedMAC(macs []string) (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, m := range NormalizeMACs(macs) {
		if b, ok := s.st.BlockedMACs[m]; ok {
			return m + " (" + b.Name + ")", true
		}
	}
	return "", false
}

type BlockedMACView struct {
	MAC string `json:"mac"`
	BlockedMAC
}

func (s *Store) BlockedMACs() []BlockedMACView {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := []BlockedMACView{}
	for m, b := range s.st.BlockedMACs {
		out = append(out, BlockedMACView{m, *b})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].BlockedAt.After(out[j].BlockedAt) })
	return out
}

// UnblockMAC lets a hardware address register again.
func (s *Store) UnblockMAC(mac string) error {
	s.mu.Lock()
	delete(s.st.BlockedMACs, strings.ToLower(mac))
	s.mu.Unlock()
	return s.Save()
}

// Unblock removes a blocked device and its MACs from the blocklist, so it
// can register again from scratch.
func (s *Store) Unblock(id string) error {
	s.mu.Lock()
	c, ok := s.st.Clients[id]
	if !ok || c.Status != Blocked {
		s.mu.Unlock()
		return errors.New("that device isn't blocked")
	}
	for _, m := range c.MACs {
		delete(s.st.BlockedMACs, m)
	}
	for m, b := range s.st.BlockedMACs {
		if b.ClientID == id {
			delete(s.st.BlockedMACs, m)
		}
	}
	delete(s.st.Clients, id)
	s.reindexLocked()
	s.mu.Unlock()
	return s.Save()
}

// SetReport stores a device's health report.
func (s *Store) SetReport(id string, r Report) {
	s.mu.Lock()
	if c, ok := s.st.Clients[id]; ok {
		r.At = time.Now()
		c.Report = &r
		s.dirty = true
	}
	s.mu.Unlock()
}

// SetRelayNets sets which of a relay's networks it serves (empty = all).
func (s *Store) SetRelayNets(id string, nets []string) error {
	s.mu.Lock()
	c, ok := s.st.Clients[id]
	if !ok {
		s.mu.Unlock()
		return errors.New("no such client")
	}
	c.RelayNets = nets
	s.mu.Unlock()
	return s.Save()
}

// SetMACs updates the hardware addresses a device reports.
func (s *Store) SetMACs(id string, macs []string) {
	macs = NormalizeMACs(macs)
	if len(macs) == 0 {
		return
	}
	s.mu.Lock()
	if c, ok := s.st.Clients[id]; ok && strings.Join(c.MACs, ",") != strings.Join(macs, ",") {
		c.MACs = macs
		s.dirty = true
	}
	s.mu.Unlock()
}

// Register records a device that asked for a key (login already checked).
func (s *Store) Register(name, host, osName, ip, devicePub string, macs []string) (Client, error) {
	c := &Client{ID: RandHex(16), Name: name, Hostname: host, OS: osName, RequestIP: ip,
		Status: Pending, CreatedAt: time.Now(), DevicePub: devicePub, MACs: NormalizeMACs(macs)}
	s.mu.Lock()
	s.st.Clients[c.ID] = c
	s.mu.Unlock()
	return *c, s.Save()
}

// AddManual creates an approved device whose key the admin copies by hand.
func (s *Store) AddManual(name, notes string, kt ntp.KeyType) (Client, error) {
	c := &Client{ID: RandHex(16), Name: name, Notes: notes, Status: Approved, Manual: true,
		CreatedAt: time.Now(), ApprovedAt: time.Now()}
	s.mu.Lock()
	s.st.Clients[c.ID] = c
	s.issueLocked(c, kt, false)
	out := *c
	s.mu.Unlock()
	return out, s.Save()
}

// Approve issues the device's first key (AES-256-CMAC).
func (s *Store) Approve(id string) (Client, error) {
	s.mu.Lock()
	c, ok := s.st.Clients[id]
	if !ok || c.Status != Pending {
		s.mu.Unlock()
		return Client{}, errors.New("only pending devices can be approved")
	}
	if c.DevicePub == "" && !c.Manual {
		s.mu.Unlock()
		return Client{}, errors.New("this request came from an older client that can't receive keys securely — delete it and register again")
	}
	c.Status = Approved
	c.ApprovedAt = time.Now()
	s.issueLocked(c, ntp.AES256, false)
	out := *c
	s.mu.Unlock()
	return out, s.Save()
}

// Block stops a device immediately: all its keys stop working, and its MAC
// addresses are blocked so it can't register again.
func (s *Store) Block(id string) error {
	s.mu.Lock()
	c, ok := s.st.Clients[id]
	if ok {
		for _, m := range c.MACs {
			s.st.BlockedMACs[m] = &BlockedMAC{Name: c.Name, ClientID: c.ID, BlockedAt: time.Now()}
		}
		c.Status = Blocked
		if c.Revoked == nil {
			c.Revoked = c.Key
			if c.OldKey != nil && !c.Delivered {
				c.Revoked = c.OldKey // the key the device actually holds
			}
		}
		c.Key, c.OldKey, c.DevicePub, c.Delivered = nil, nil, "", false
		s.reindexLocked()
	}
	s.mu.Unlock()
	if !ok {
		return errors.New("no such client")
	}
	return s.Save()
}

func (s *Store) Update(id, name, notes string) error {
	s.mu.Lock()
	c, ok := s.st.Clients[id]
	if ok {
		c.Name, c.Notes = name, notes
	}
	s.mu.Unlock()
	if !ok {
		return errors.New("no such client")
	}
	return s.Save()
}

func (s *Store) Delete(id string) error {
	s.mu.Lock()
	delete(s.st.Clients, id)
	s.reindexLocked()
	s.mu.Unlock()
	return s.Save()
}

// ---------- keys ----------

// Rekey issues new keys to the given approved devices. Unless revokeOld is
// set, each device's current key keeps working until it starts using the new
// one. Returns how many devices got a new key.
func (s *Store) Rekey(ids []string, revokeOld bool, kt ntp.KeyType) (int, error) {
	s.mu.Lock()
	n := 0
	for _, id := range ids {
		c, ok := s.st.Clients[id]
		if !ok || c.Status != Approved {
			continue
		}
		t := kt
		if t == "" && c.Key != nil {
			t = c.Key.Type
		}
		s.issueLocked(c, t, !revokeOld)
		n++
	}
	s.mu.Unlock()
	if n == 0 {
		return 0, errors.New("no approved devices selected")
	}
	return n, s.Save()
}

// StopOldKey ends the grace period: only the newest key works from now on.
func (s *Store) StopOldKey(id string) error {
	s.mu.Lock()
	c, ok := s.st.Clients[id]
	if ok {
		c.OldKey = nil
		s.reindexLocked()
	}
	s.mu.Unlock()
	if !ok {
		return errors.New("no such client")
	}
	return s.Save()
}

type MasterInfo struct {
	Version   int       `json:"version"`
	Created   time.Time `json:"created"`
	Active    bool      `json:"active"`
	Retired   bool      `json:"retired"`
	RetiredAt time.Time `json:"retired_at,omitempty"`
	Devices   int       `json:"devices"` // devices whose current or old key comes from it
}

func (s *Store) Masters() []MasterInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	use := map[int]int{}
	for _, c := range s.st.Clients {
		if c.Status != Approved {
			continue
		}
		seen := map[int]bool{}
		for _, k := range []*KeySlot{c.Key, c.OldKey} {
			if k != nil && !seen[k.Master] {
				use[k.Master]++
				seen[k.Master] = true
			}
		}
	}
	var out []MasterInfo
	for i := len(s.st.Masters) - 1; i >= 0; i-- {
		m := s.st.Masters[i]
		out = append(out, MasterInfo{m.Version, m.Created, m.Version == s.st.Active, m.Retired, m.RetiredAt, use[m.Version]})
	}
	if use[0] > 0 {
		out = append(out, MasterInfo{Version: 0, Devices: use[0]}) // legacy keys
	}
	return out
}

// NewMaster creates a master key and makes it the one new keys come from.
// Existing keys keep working.
func (s *Store) NewMaster() (int, error) {
	s.mu.Lock()
	v := 1
	for _, m := range s.st.Masters {
		if m.Version >= v {
			v = m.Version + 1
		}
	}
	s.st.Masters = append(s.st.Masters, &Master{Version: v, Secret: hex.EncodeToString(keys.NewMaster()), Created: time.Now()})
	s.st.Active = v
	s.mu.Unlock()
	return v, s.Save()
}

// DevicesOnMaster lists approved devices whose current key comes from master v
// (0 = pre-v0.4 keys).
func (s *Store) DevicesOnMaster(v int) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var ids []string
	for _, c := range s.st.Clients {
		if c.Status == Approved && c.Key != nil && c.Key.Master == v {
			ids = append(ids, c.ID)
		}
	}
	return ids
}

// RetireMaster permanently disables a (non-active) master key: every key
// derived from it stops working at once. Its secret is erased.
func (s *Store) RetireMaster(v int) error {
	s.mu.Lock()
	m := s.masterLocked(v)
	switch {
	case m == nil:
		s.mu.Unlock()
		return errors.New("no such master key")
	case v == s.st.Active:
		s.mu.Unlock()
		return errors.New("the active master key can't be retired — generate a new one first")
	}
	m.Retired, m.RetiredAt, m.Secret = true, time.Now(), ""
	// drop slots that can no longer work
	for _, c := range s.st.Clients {
		if c.OldKey != nil && c.OldKey.Master == v {
			c.OldKey = nil
		}
	}
	s.reindexLocked()
	s.mu.Unlock()
	return s.Save()
}

// ---------- hot path & delivery ----------

// LookupKey finds the key for an NTP request.
func (s *Store) LookupKey(keyID uint32) (*ntp.Key, string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.byKey[keyID]
	if !ok || c.Status != Approved {
		return nil, "", false
	}
	slot := c.Key
	if slot == nil || slot.KeyID != keyID {
		slot = c.OldKey
	}
	if slot == nil || slot.KeyID != keyID {
		return nil, "", false
	}
	raw, err := s.deriveLocked(c, slot)
	if err != nil {
		return nil, "", false
	}
	return &ntp.Key{ID: keyID, Type: slot.Type, Raw: raw}, c.ID, true
}

// KeyUsed records that a device used keyID successfully. Using the newest key
// proves the device has it, which ends the old key's grace period.
func (s *Store) KeyUsed(clientID string, keyID uint32) {
	s.mu.Lock()
	c, ok := s.st.Clients[clientID]
	changed := false
	if ok && c.Key != nil && c.Key.KeyID == keyID {
		if !c.Delivered || c.DevicePub != "" {
			c.Delivered, c.DevicePub = true, ""
			changed = true
		}
		if c.OldKey != nil {
			c.OldKey = nil
			s.reindexLocked()
			changed = true
		}
	}
	s.mu.Unlock()
	if changed {
		go s.Save()
	}
}

// Material returns the current key of a device, ready to send.
func (s *Store) Material(id string, ntpPort int) (keys.KeyPayload, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.st.Clients[id]
	if !ok || c.Status != Approved || c.Key == nil {
		return keys.KeyPayload{}, errors.New("no key")
	}
	raw, err := s.deriveLocked(c, c.Key)
	if err != nil {
		return keys.KeyPayload{}, err
	}
	return keys.KeyPayload{KeyID: c.Key.KeyID, KeyType: c.Key.Type, Key: raw, Issued: c.Key.Issued, NTPPort: ntpPort}, nil
}

// CheckinKey returns the raw key a device signed a check-in with. isOld means
// the device is still on its previous key (it should receive the new one);
// blocked means the device was blocked and this key only signs that notice.
func (s *Store) CheckinKey(id string, keyID uint32) (raw []byte, isOld, blocked bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.st.Clients[id]
	if !ok {
		return nil, false, false, errors.New("unknown device")
	}
	slots := []*KeySlot{c.Key, c.OldKey}
	if c.Status == Blocked {
		slots = []*KeySlot{c.Revoked}
	} else if c.Status != Approved {
		return nil, false, false, errors.New("not approved")
	}
	for i, k := range slots {
		if k != nil && k.KeyID == keyID {
			raw, err := s.deriveLocked(c, k)
			return raw, i == 1, c.Status == Blocked, err
		}
	}
	return nil, false, false, errors.New("unknown key")
}

func (s *Store) Touch(id, ip string) {
	s.mu.Lock()
	if c, ok := s.st.Clients[id]; ok {
		c.LastSeen = time.Now()
		c.LastIP = ip
		c.Requests++
		s.dirty = true
	}
	s.mu.Unlock()
}
