//go:build linux

package main

import (
	"os"
	"os/exec"
	"strings"
)

// Linux desktops: GNOME (Ubuntu's desktop) reads the top-bar clock format from
// dconf. The system agent sets it — and locks it — in the system database, so
// it applies to every user, including new ones. Headless machines (no dconf)
// have no clock on screen, so nothing is changed there.

var (
	dconfRoot    = "/etc/dconf"
	dconfProfile = dconfRoot + "/profile/user"
	dconfKeyFile = dconfRoot + "/db/local.d/00-advntp-clock"
	dconfLock    = dconfRoot + "/db/local.d/locks/00-advntp-clock"
)

const (
	dconfKeyBody = "# Advanced Time Client: 24-hour clock (set on the time server)\n[org/gnome/desktop/interface]\nclock-format='24h'\n"
	dconfLockBdy = "/org/gnome/desktop/interface/clock-format\n"
)

func fileIs(path, body string) bool {
	b, err := os.ReadFile(path)
	return err == nil && string(b) == body
}

func osClockFormat(want, system bool, b clockBackup) string {
	if !system || osName() == "android" {
		return ""
	}
	if _, err := exec.LookPath("dconf"); err != nil {
		if !want {
			delete(b, "dconf")
		}
		return ""
	}
	if want {
		prof, perr := os.ReadFile(dconfProfile)
		profOK := perr == nil && strings.Contains(string(prof), "system-db:local")
		if profOK && fileIs(dconfKeyFile, dconfKeyBody) && fileIs(dconfLock, dconfLockBdy) {
			return ""
		}
		if !profOK {
			if perr != nil {
				b.remember("dconf", "profile", nil)
				_ = os.MkdirAll(dconfRoot+"/profile", 0o755)
				_ = os.WriteFile(dconfProfile, []byte("user-db:user\nsystem-db:local\n"), 0o644)
			} else {
				orig := string(prof)
				b.remember("dconf", "profile", &orig)
				_ = os.WriteFile(dconfProfile, []byte(strings.TrimRight(orig, "\n")+"\nsystem-db:local\n"), 0o644)
			}
		}
		b.remember("dconf", "files", nil)
		_ = os.MkdirAll(dconfRoot+"/db/local.d/locks", 0o755)
		_ = os.WriteFile(dconfKeyFile, []byte(dconfKeyBody), 0o644)
		_ = os.WriteFile(dconfLock, []byte(dconfLockBdy), 0o644)
		_, _ = sh("dconf", "update")
		return "24-hour clock set for all desktop users (GNOME)"
	}
	saved, ok := b["dconf"]
	if !ok {
		return ""
	}
	_ = os.Remove(dconfKeyFile)
	_ = os.Remove(dconfLock)
	if p, has := saved["profile"]; has {
		if p == nil {
			_ = os.Remove(dconfProfile)
		} else {
			_ = os.WriteFile(dconfProfile, []byte(*p), 0o644)
		}
	}
	_, _ = sh("dconf", "update")
	delete(b, "dconf")
	return "original clock format restored (GNOME)"
}
