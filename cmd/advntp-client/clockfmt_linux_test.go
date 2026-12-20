//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLinuxClockFormat(t *testing.T) {
	d := t.TempDir()
	bin := filepath.Join(d, "bin")
	os.MkdirAll(bin, 0o755)
	log := filepath.Join(d, "dconf.log")
	os.WriteFile(filepath.Join(bin, "dconf"), []byte("#!/bin/sh\necho \"$@\" >> "+log+"\n"), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	dconfRoot = filepath.Join(d, "etc/dconf")
	dconfProfile = dconfRoot + "/profile/user"
	dconfKeyFile = dconfRoot + "/db/local.d/00-advntp-clock"
	dconfLock = dconfRoot + "/db/local.d/locks/00-advntp-clock"
	os.MkdirAll(dconfRoot+"/profile", 0o755)
	os.WriteFile(dconfProfile, []byte("user-db:user\n"), 0o644) // existing profile without system db

	b := clockBackup{}
	if n := osClockFormat(true, true, b); n == "" {
		t.Fatal("nothing applied")
	}
	if !fileIs(dconfKeyFile, dconfKeyBody) || !fileIs(dconfLock, dconfLockBdy) {
		t.Fatal("dconf files missing")
	}
	if p, _ := os.ReadFile(dconfProfile); string(p) != "user-db:user\nsystem-db:local\n" {
		t.Fatalf("profile %q", p)
	}
	if n := osClockFormat(true, true, b); n != "" {
		t.Fatal("re-applied although unchanged:", n)
	}
	os.Remove(dconfLock) // someone removed the lock
	if n := osClockFormat(true, true, b); n == "" {
		t.Fatal("lock not put back")
	}
	if n := osClockFormat(false, true, b); n == "" || len(b) != 0 {
		t.Fatal("not restored", b)
	}
	if p, _ := os.ReadFile(dconfProfile); string(p) != "user-db:user\n" {
		t.Fatalf("profile not restored: %q", p)
	}
	if _, err := os.Stat(dconfKeyFile); err == nil {
		t.Fatal("key file left")
	}
	if l, _ := os.ReadFile(log); strings.Count(string(l), "update") != 3 {
		t.Fatalf("dconf update calls: %q", l)
	}
	// app (not system) mode changes nothing
	if osClockFormat(true, false, clockBackup{}) != "" {
		t.Fatal("app mode changed settings")
	}
}

func TestClockPrefs(t *testing.T) {
	srvPrefs.known = false
	if _, k := clock24(); k {
		t.Fatal("known before server said")
	}
	setServerPrefs(`{"clock":"24h"}`)
	if w, k := clock24(); !w || !k {
		t.Fatal("24h not set")
	}
	setServerPrefs(`{"clock":""}`)
	if w, _ := clock24(); w {
		t.Fatal("still 24h")
	}
}
