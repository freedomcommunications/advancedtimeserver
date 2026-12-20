//go:build darwin

package main

// Mac system time client: a LaunchDaemon (runs as root at startup, before
// anyone signs in, and is restarted if it stops) that keeps the clock, plus
// Apple's own network time switched off so it can't fight it:
//
//   - "Set time and date automatically" off (systemsetup -setusingnetworktime off)
//   - re-checked every minute (osTimeGuard); switched off again and reported
//     on the Dashboard if something turned it back on
//   - uninstall puts it back the way it was (mac-time-backup.json)

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	macLabel  = "com.advntp.client"
	macPlist  = "/Library/LaunchDaemons/" + macLabel + ".plist"
	macLogDir = "/Library/Logs/advntp"
)

func macTimeBackupPath() string { return filepath.Join(systemDir(), "mac-time-backup.json") }

const macPlistBody = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key><string>` + macLabel + `</string>
	<key>ProgramArguments</key>
	<array>
		<string>` + binPath + `</string>
		<string>agent</string>
		<string>-system</string>
	</array>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><true/>
	<key>ThrottleInterval</key><integer>10</integer>
	<key>StandardOutPath</key><string>` + macLogDir + `/client.log</string>
	<key>StandardErrorPath</key><string>` + macLogDir + `/client.log</string>
</dict>
</plist>
`

// networkTimeOn reports Apple's "Set time and date automatically".
func networkTimeOn() (on bool, known bool) {
	out, err := exec.Command("systemsetup", "-getusingnetworktime").CombinedOutput()
	s := strings.ToLower(string(out))
	switch {
	case err != nil:
		return false, false
	case strings.Contains(s, ": on"):
		return true, true
	case strings.Contains(s, ": off"):
		return false, true
	}
	return false, false
}

func setNetworkTime(on bool) error {
	v := map[bool]string{true: "on", false: "off"}[on]
	if out, err := exec.Command("systemsetup", "-setusingnetworktime", v).CombinedOutput(); err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// lockMacTime switches Apple's network time off. Returns what it had to change.
func lockMacTime() []string {
	on, known := networkTimeOn()
	if !known || !on {
		return nil
	}
	if _, err := os.Stat(macTimeBackupPath()); err != nil {
		_ = os.MkdirAll(systemDir(), 0o755)
		_ = os.WriteFile(macTimeBackupPath(), []byte(`{"network_time":"on"}`), 0o644)
	}
	if err := setNetworkTime(false); err != nil {
		return []string{"couldn't switch off Set time automatically: " + err.Error()}
	}
	return []string{"Set time and date automatically"}
}

func unlockMacTime() {
	b, err := os.ReadFile(macTimeBackupPath())
	if err != nil {
		return // it was off before we came: leave it off
	}
	if strings.Contains(string(b), `"on"`) {
		_ = setNetworkTime(true)
		fmt.Println("switched Set time and date automatically back on")
	}
	_ = os.Remove(macTimeBackupPath())
}

func installServiceMac(importPath string) error {
	if os.Geteuid() != 0 {
		return errors.New("run as administrator (sudo)")
	}
	if err := requireApproved(importPath); err != nil {
		return err
	}
	if err := os.MkdirAll(systemDir(), 0o755); err != nil {
		return err
	}
	if importPath != "" {
		if _, err := os.Stat(importPath); err == nil {
			if err := copyFile(importPath, filepath.Join(systemDir(), "client.json"), 0o600); err != nil {
				return fmt.Errorf("import config: %w", err)
			}
		}
	}
	exe, _ := os.Executable()
	if exe, _ = filepath.EvalSymlinks(exe); exe != binPath {
		_ = os.MkdirAll(filepath.Dir(binPath), 0o755)
		if err := copyFile(exe, binPath, 0o755); err != nil {
			return fmt.Errorf("install program: %w", err)
		}
	}
	if changed := lockMacTime(); len(changed) > 0 {
		fmt.Println("switched off:", strings.Join(changed, ", "))
	}
	_ = os.MkdirAll(macLogDir, 0o755)
	_, _ = sh("launchctl", "bootout", "system/"+macLabel) // an older copy
	if err := os.WriteFile(macPlist, []byte(macPlistBody), 0o644); err != nil {
		return err
	}
	_, _ = sh("launchctl", "enable", "system/"+macLabel)
	if out, err := sh("launchctl", "bootstrap", "system", macPlist); err != nil {
		// older macOS
		if out2, err2 := sh("launchctl", "load", "-w", macPlist); err2 != nil {
			return fmt.Errorf("start service: %v %s / %v %s", err, out, err2, out2)
		}
	}
	fmt.Println("Installed: Advanced Time Client now keeps this Mac's clock (starts at boot).")
	return nil
}

func uninstallServiceMac() error {
	if os.Geteuid() != 0 {
		return errors.New("run as administrator (sudo)")
	}
	if _, err := sh("launchctl", "bootout", "system/"+macLabel); err != nil {
		_, _ = sh("launchctl", "unload", "-w", macPlist)
	}
	_ = os.Remove(macPlist)
	restoreClockFormat(true)
	unlockMacTime()
	fmt.Println("Removed: macOS keeps its own time again. (Registration kept in", systemDir(), ")")
	return nil
}
