package main

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"
)

// 24-hour clock display, set on the server (Settings → "Show clients' clocks
// in 24-hour time") and sent with every check-in reply (signed). The client
// changes how this computer shows its clock, re-applies it after each check-in
// (so a local change is switched back within a minute), and puts the original
// format back when the server setting is turned off or the client is
// uninstalled. The originals are kept in clock-format-backup.json.
//
//   Windows (system time client): every user's taskbar/clock format, the
//     sign-in screen, and the profile new users start from
//   Linux (system time client): GNOME's top-bar clock for every user (dconf)
//   Mac (app): the menu-bar clock and apps of the logged-in user
//   Android: only the app (Android doesn't let apps change the phone's format)

var srvPrefs struct {
	sync.Mutex
	clock string // "24h" or "" (the computer's own format)
	known bool   // the server sent preferences (older servers don't)
}

func setServerPrefs(js string) {
	var p struct {
		Clock     string   `json:"clock"`
		RelayNets []string `json:"relay_nets"`
	}
	if json.Unmarshal([]byte(js), &p) != nil {
		return
	}
	relaySetChoice(p.RelayNets) // relays: which networks to serve (none = all)
	srvPrefs.Lock()
	srvPrefs.clock, srvPrefs.known = p.Clock, true
	srvPrefs.Unlock()
}

// clock24 reports whether the server asks for 24-hour clocks.
func clock24() (want, known bool) {
	srvPrefs.Lock()
	defer srvPrefs.Unlock()
	return srvPrefs.clock == "24h", srvPrefs.known
}

// clockBackup: location (registry hive, dconf, defaults domain…) → value
// name → original value; nil means the value didn't exist.
type clockBackup map[string]map[string]*string

var clockMu sync.Mutex // one apply at a time

func clockBackupPath(system bool) string {
	if system {
		return filepath.Join(systemDir(), "clock-format-backup.json")
	}
	return filepath.Join(filepath.Dir(defaultCfgPath()), "clock-format-backup.json")
}

func loadClockBackup(path string) clockBackup {
	b := clockBackup{}
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &b)
	}
	return b
}

func saveClockBackup(path string, b clockBackup) {
	if len(b) == 0 {
		_ = os.Remove(path)
		return
	}
	data, _ := json.MarshalIndent(b, "", "  ")
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	_ = os.WriteFile(path, data, 0o600)
}

// remember records a value's original once (the first time we change it).
func (b clockBackup) remember(loc, name string, val *string) {
	if b[loc] == nil {
		b[loc] = map[string]*string{}
	}
	if _, ok := b[loc][name]; !ok {
		b[loc][name] = val
	}
}

// applyClockPref runs after each check-in: forces or restores the format.
func applyClockPref(system bool) {
	want, known := clock24()
	if !known {
		return
	}
	clockMu.Lock()
	defer clockMu.Unlock()
	path := clockBackupPath(system)
	b := loadClockBackup(path)
	if !want && len(b) == 0 {
		return // nothing of ours to undo
	}
	note := osClockFormat(want, system, b)
	saveClockBackup(path, b)
	if note != "" {
		log.Printf("clock format: %s", note)
	}
}

// restoreClockFormat puts the original format back (uninstall).
func restoreClockFormat(system bool) {
	clockMu.Lock()
	defer clockMu.Unlock()
	path := clockBackupPath(system)
	b := loadClockBackup(path)
	if len(b) == 0 {
		return
	}
	osClockFormat(false, system, b)
	saveClockBackup(path, b)
}
