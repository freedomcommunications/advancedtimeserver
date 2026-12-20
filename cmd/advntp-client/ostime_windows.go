//go:build windows

package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Windows Time lockdown. While this client is the system time client, Windows
// Time must not be able to touch the clock — not by "Set time automatically",
// "Sync now", its scheduled tasks, network/domain triggers, or Hyper-V:
//
//   - the W32Time service is stopped and set to Disabled, its start triggers removed
//   - its config is set to Type=NoSync and its NTP client off, so even if
//     something starts it, it doesn't sync
//   - the "Time Synchronization" scheduled tasks are disabled
//   - Hyper-V's time sync service (vmictimesync), if present, is stopped and disabled
//
// The agent re-checks this every minute (osTimeGuard) and undoes anything that
// switched it back on, reporting it on the server's Dashboard. uninstall-service
// restores what was there before (saved in windows-time-backup.json).

const (
	w32Params    = `HKLM\SYSTEM\CurrentControlSet\Services\W32Time\Parameters`
	w32NtpClient = `HKLM\SYSTEM\CurrentControlSet\Services\W32Time\TimeProviders\NtpClient`
)

var w32Tasks = []string{
	`\Microsoft\Windows\Time Synchronization\SynchronizeTime`,
	`\Microsoft\Windows\Time Synchronization\ForceSynchronizeTime`,
}

type w32Backup struct {
	Type       string `json:"type"`
	NtpEnabled string `json:"ntp_enabled"`
}

func w32BackupPath() string { return filepath.Join(systemDir(), "windows-time-backup.json") }

// regGet returns a registry value as reg.exe prints it ("NTP", "0x1"), or "".
func regGet(key, name string) string {
	out, err := run("reg", "query", key, "/v", name)
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) >= 3 && strings.EqualFold(f[0], name) && strings.HasPrefix(f[1], "REG_") {
			return strings.Join(f[2:], " ")
		}
	}
	return ""
}

func regSet(key, name, typ, val string) {
	_, _ = run("reg", "add", key, "/v", name, "/t", typ, "/d", val, "/f")
}

// svcState: sc.exe prints numbers that aren't translated: STATE 1=stopped 4=running; START_TYPE 4=disabled.
func svcField(args []string, field string) string {
	out, err := run("sc.exe", args...)
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(out, "\n") {
		if i := strings.Index(l, ":"); i > 0 && strings.TrimSpace(l[:i]) == field {
			if f := strings.Fields(l[i+1:]); len(f) > 0 {
				return f[0]
			}
		}
	}
	return ""
}

func lockSvc(name string) (fixed []string) {
	if st := svcField([]string{"query", name}, "STATE"); st != "" && st != "1" {
		_, _ = run("sc.exe", "stop", name)
		fixed = append(fixed, "running")
	}
	if st := svcField([]string{"qc", name}, "START_TYPE"); st != "" && st != "4" {
		_, _ = run("sc.exe", "config", name, "start=", "disabled")
		fixed = append(fixed, "allowed to start")
	}
	return fixed
}

// lockWindowsTime makes sure Windows Time can't set the clock. full also
// re-applies the settings that can't be checked cheaply (triggers, tasks).
// It returns what had been switched back on.
func lockWindowsTime(full bool) []string {
	if _, err := os.Stat(w32BackupPath()); err != nil {
		b := w32Backup{Type: regGet(w32Params, "Type"), NtpEnabled: regGet(w32NtpClient, "Enabled")}
		if b.Type != "" && !strings.EqualFold(b.Type, "NoSync") {
			_ = os.MkdirAll(systemDir(), 0o755)
			if j, err := json.Marshal(b); err == nil {
				_ = os.WriteFile(w32BackupPath(), j, 0o644)
			}
		}
	}
	fixed := lockSvc("w32time")
	if t := regGet(w32Params, "Type"); t != "" && !strings.EqualFold(t, "NoSync") {
		regSet(w32Params, "Type", "REG_SZ", "NoSync")
		fixed = append(fixed, "set to sync with "+t)
	}
	if e := regGet(w32NtpClient, "Enabled"); e != "" && e != "0x0" {
		regSet(w32NtpClient, "Enabled", "REG_DWORD", "0")
		fixed = append(fixed, "NTP client on")
	}
	if svcField([]string{"query", "vmictimesync"}, "STATE") != "" {
		if f := lockSvc("vmictimesync"); len(f) > 0 {
			fixed = append(fixed, "Hyper-V time sync "+strings.Join(f, ", "))
		}
	}
	if full {
		_, _ = run("sc.exe", "triggerinfo", "w32time", "delete")
		for _, t := range w32Tasks {
			_, _ = run("schtasks", "/Change", "/TN", t, "/Disable")
		}
	}
	return fixed
}

func unlockWindowsTime() {
	b := w32Backup{Type: "NTP", NtpEnabled: "1"}
	if j, err := os.ReadFile(w32BackupPath()); err == nil {
		_ = json.Unmarshal(j, &b)
		if b.NtpEnabled == "0x0" || b.NtpEnabled == "0" {
			b.NtpEnabled = "0"
		} else {
			b.NtpEnabled = "1"
		}
	}
	if b.Type == "" || strings.EqualFold(b.Type, "NoSync") {
		b.Type = "NTP"
	}
	regSet(w32Params, "Type", "REG_SZ", b.Type)
	regSet(w32NtpClient, "Enabled", "REG_DWORD", b.NtpEnabled)
	for _, t := range w32Tasks {
		_, _ = run("schtasks", "/Change", "/TN", t, "/Enable")
	}
	_, _ = run("sc.exe", "triggerinfo", "w32time", "start/domainjoin", "stop/domainleave")
	_, _ = run("sc.exe", "config", "w32time", "start=", "demand")
	_, _ = run("sc.exe", "start", "w32time")
	_, _ = run("w32tm", "/config", "/update")
	_, _ = run("w32tm", "/resync", "/nowait")
	_ = os.Remove(w32BackupPath())
}

// osTimeGuard runs in the system agent: every minute it makes sure Windows Time
// is still off, and turns it off again if something switched it back on.
func osTimeGuard() {
	for n := 0; ; n++ {
		if fixed := lockWindowsTime(n%10 == 0); len(fixed) > 0 {
			msg := fmt.Sprintf("%s: Windows Time had been switched back on (%s) — turned it off again",
				time.Now().Format("15:04"), strings.Join(fixed, ", "))
			log.Print(msg)
			setGuardNote(msg)
		}
		time.Sleep(time.Minute)
	}
}
