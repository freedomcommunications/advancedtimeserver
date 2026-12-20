//go:build !windows

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

func readPassword(label string) string {
	fmt.Fprint(os.Stderr, label)
	_ = exec.Command("stty", "-F", "/dev/tty", "-echo").Run()
	_ = exec.Command("stty", "-f", "/dev/tty", "-echo").Run() // macOS spelling
	l, _ := stdin.ReadString('\n')
	_ = exec.Command("stty", "-F", "/dev/tty", "echo").Run()
	_ = exec.Command("stty", "-f", "/dev/tty", "echo").Run()
	fmt.Fprintln(os.Stderr)
	return strings.TrimRight(l, "\r\n")
}

// The client installs as advntp-client, the relay as advntp-relay (one or
// the other per machine: they share /etc/advntp).
const unitPath = "/etc/systemd/system/" + progName + ".service"
const binPath = "/usr/local/bin/" + progName
const disabledList = "/etc/advntp/disabled-services"

const unit = `[Unit]
Description=` + productName + ` - authenticated time sync (replaces systemd-timesyncd/chrony)
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=` + binPath + ` agent -system
Restart=always
RestartSec=10

[Install]
WantedBy=multi-user.target
`

// otherProduct is the unit of the other program (client ↔ relay).
func otherProduct() (unitFile, name string) {
	if isRelay {
		return "/etc/systemd/system/advntp-client.service", "Advanced Time Client"
	}
	return "/etc/systemd/system/advntp-relay.service", "Advanced Time Relay"
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func sh(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	out.Close()
	return os.Rename(tmp, dst)
}

func installService(importPath string) error {
	if runtime.GOOS == "darwin" && !isRelay {
		return installServiceMac(importPath)
	}
	if runtime.GOOS != "linux" {
		return errors.New("install-service is only available on Linux, Windows and macOS")
	}
	if os.Geteuid() != 0 {
		return errors.New("run as root (sudo)")
	}
	if _, err := exec.LookPath("systemctl"); err != nil {
		return errors.New("systemd not found")
	}
	if u, name := otherProduct(); fileExists(u) {
		return fmt.Errorf("%s is already installed on this machine — uninstall it first (sudo %s uninstall-service)", name,
			map[bool]string{true: "advntp-client", false: "advntp-relay"}[isRelay])
	}
	if err := requireApproved(importPath); err != nil {
		return err
	}
	removeLegacyService()
	exe, _ := os.Executable()
	if exe, _ = filepath.EvalSymlinks(exe); exe != binPath {
		if err := copyFile(exe, binPath, 0o755); err != nil {
			return fmt.Errorf("install binary: %w", err)
		}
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

	// Only Advanced Time Client may set the clock: stop, disable and mask
	// every other time service (uninstall puts them back).
	lockLinuxTime(true)

	if err := os.WriteFile(unitPath, []byte(unit), 0o644); err != nil {
		return err
	}
	_, _ = sh("systemctl", "daemon-reload")
	if isRelay {
		openRelayFirewall()
	}
	if out, err := sh("systemctl", "enable", "--now", progName); err != nil {
		return fmt.Errorf("enable service: %v: %s", err, out)
	}
	_, _ = sh("systemctl", "restart", progName)
	if isRelay {
		fmt.Println("Installed: advntp-relay keeps this machine's clock and serves time (NTP, port 123) to devices on its local network.")
	} else {
		fmt.Println("Installed: advntp-client service now keeps this machine's clock.")
	}
	return nil
}

// removeLegacyService stops and removes the service installed under the old
// name (ntpauth-client, v0.2.x). Its config was already moved by migrateLegacyDirs.
func removeLegacyService() {
	const oldUnit = "/etc/systemd/system/" + legacyName + "-client.service"
	if _, err := os.Stat(oldUnit); err != nil {
		return
	}
	_, _ = sh("systemctl", "disable", "--now", legacyName+"-client")
	_ = os.Remove(oldUnit)
	_ = os.Remove("/usr/local/bin/" + legacyName + "-client")
	_, _ = sh("systemctl", "daemon-reload")
	fmt.Println("removed the old " + legacyName + "-client service")
}

func uninstallService() error {
	if runtime.GOOS == "darwin" && !isRelay {
		return uninstallServiceMac()
	}
	if runtime.GOOS != "linux" {
		return errors.New("nothing to uninstall on this OS")
	}
	if os.Geteuid() != 0 {
		return errors.New("run as root (sudo)")
	}
	_, _ = sh("systemctl", "disable", "--now", progName)
	if isRelay {
		closeRelayFirewall()
	}
	resetRate()
	restoreClockFormat(true)
	_ = os.Remove(unitPath)
	_, _ = sh("systemctl", "daemon-reload")
	unlockLinuxTime()
	fmt.Println("Removed: the OS time client is back in charge. (Registration kept in", systemDir(), ")")
	return nil
}
