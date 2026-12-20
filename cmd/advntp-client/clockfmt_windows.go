//go:build windows

package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Windows keeps the time format per user under Control Panel\International.
// The system agent (SYSTEM) changes every loaded user hive (signed-in users,
// picked up within a minute of signing in), .DEFAULT (the sign-in screen) and
// the Default profile new users are created from.

var winClock24 = [][3]string{ // name, type, value
	{"sShortTime", "REG_SZ", "HH:mm"},
	{"sTimeFormat", "REG_SZ", "HH:mm:ss"},
	{"iTime", "REG_SZ", "1"},
	{"iTLZero", "REG_SZ", "1"},
}

const intlSub = `\Control Panel\International`
const defaultHive = `HKU\advntp-default-profile`

var userSID = regexp.MustCompile(`(?i)^HKEY_USERS\\(S-1-5-21-[0-9-]+|S-1-12-1-[0-9-]+|\.DEFAULT)$`)

// regValues lists a key's values (name → data as reg.exe prints it).
func regValues(key string) map[string]string {
	out, err := run("reg", "query", key)
	if err != nil {
		return nil
	}
	m := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) >= 2 && strings.HasPrefix(f[1], "REG_") {
			m[f[0]] = strings.Join(f[2:], " ")
		}
	}
	return m
}

func loadedHives(system bool) []string {
	if !system {
		return []string{"HKCU"}
	}
	out, _ := run("reg", "query", "HKU")
	var hives []string
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if m := userSID.FindStringSubmatch(l); m != nil {
			hives = append(hives, "HKU\\"+m[1])
		}
	}
	return hives
}

// applyHive forces (or restores) the format in one hive. Returns true if it changed anything.
func applyHive(hive string, want bool, b clockBackup) bool {
	key := hive + intlSub
	cur := regValues(key)
	if cur == nil && !want {
		delete(b, hive)
		return false
	}
	changed := false
	if want {
		for _, v := range winClock24 {
			old, ok := cur[v[0]]
			if ok && old == v[2] {
				continue
			}
			if ok {
				o := old
				b.remember(hive, v[0], &o)
			} else {
				b.remember(hive, v[0], nil)
			}
			regSet(key, v[0], v[1], v[2])
			changed = true
		}
		return changed
	}
	for name, orig := range b[hive] {
		if orig == nil {
			_, _ = run("reg", "delete", key, "/v", name, "/f")
		} else {
			regSet(key, name, "REG_SZ", *orig)
		}
		changed = true
	}
	delete(b, hive)
	return changed
}

func osClockFormat(want, system bool, b clockBackup) string {
	if !system {
		return "" // only the system time client changes Windows settings
	}
	var changed []string
	for _, h := range loadedHives(system) {
		if (want || b[h] != nil) && applyHive(h, want, b) {
			changed = append(changed, h)
		}
	}
	// The Default profile new users start from: only when switching on or off.
	if system {
		if _, done := b[defaultHive]; want != done {
			nt := filepath.Join(os.Getenv("SystemDrive")+`\`, "Users", "Default", "NTUSER.DAT")
			if _, err := run("reg", "load", defaultHive, nt); err == nil {
				applyHive(defaultHive, want, b)
				if want && b[defaultHive] == nil {
					b[defaultHive] = map[string]*string{} // done, nothing to restore
				}
				_, _ = run("reg", "unload", defaultHive)
			}
		}
	}
	// Signed-out users keep their backup entry until they sign in again
	// (their hive isn't loaded); the next run then restores them.
	if len(changed) == 0 {
		return ""
	}
	if want {
		return "24-hour clock set for " + strings.Join(changed, ", ")
	}
	return "original clock format restored for " + strings.Join(changed, ", ")
}
