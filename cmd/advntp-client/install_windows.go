//go:build windows

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf16"
)

const taskName = "advntp-client"

func readPassword(label string) string {
	fmt.Print(label)
	l, _ := stdin.ReadString('\n')
	return strings.TrimRight(l, "\r\n")
}

func isAdmin() bool {
	// Opening the physical drive needs admin rights; cheap reliable check.
	f, err := os.Open(`\\.\PHYSICALDRIVE0`)
	if err != nil {
		return false
	}
	f.Close()
	return true
}

func run(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func installDir() string {
	pf := os.Getenv("ProgramFiles")
	if pf == "" {
		pf = `C:\Program Files`
	}
	return filepath.Join(pf, "advntp")
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".new"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	out.Close()
	_ = os.Remove(dst)
	return os.Rename(tmp, dst)
}

// Task Scheduler XML: start at boot as SYSTEM, never time out, run on
// battery, restart if it crashes.
const taskXML = `<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo><Description>Advanced Time Client: authenticated time sync (replaces Windows Time)</Description></RegistrationInfo>
  <Triggers><BootTrigger><Enabled>true</Enabled></BootTrigger></Triggers>
  <Principals><Principal id="Author"><UserId>S-1-5-18</UserId><RunLevel>HighestAvailable</RunLevel></Principal></Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>true</StartWhenAvailable>
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <Hidden>false</Hidden>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>4</Priority>
    <RestartOnFailure><Interval>PT1M</Interval><Count>999</Count></RestartOnFailure>
  </Settings>
  <Actions Context="Author"><Exec><Command>%s</Command><Arguments>agent -system</Arguments></Exec></Actions>
</Task>`

func xmlEscape(s string) string {
	var b bytes.Buffer
	for _, r := range s {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func utf16File(path, s string) error {
	u := utf16.Encode([]rune(s))
	buf := []byte{0xFF, 0xFE}
	for _, c := range u {
		buf = append(buf, byte(c), byte(c>>8))
	}
	return os.WriteFile(path, buf, 0o600)
}

func installService(importPath string) error {
	if !isAdmin() {
		return errors.New("run this as Administrator")
	}
	if err := requireApproved(importPath); err != nil {
		return err
	}
	// Old name (v0.2.x): stop and remove its startup task and program copy.
	if _, err := run("schtasks", "/Query", "/TN", legacyName+"-client"); err == nil {
		_, _ = run("schtasks", "/End", "/TN", legacyName+"-client")
		_, _ = run("schtasks", "/Delete", "/F", "/TN", legacyName+"-client")
		_ = os.RemoveAll(filepath.Join(filepath.Dir(installDir()), legacyName))
		fmt.Println("removed the old " + legacyName + "-client task")
	}
	dir := installDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	exe, _ := os.Executable()
	target := filepath.Join(dir, "advntp-client.exe")
	_, _ = run("schtasks", "/End", "/TN", taskName) // release the old exe
	if !strings.EqualFold(filepath.Clean(exe), filepath.Clean(target)) {
		if err := copyFile(exe, target); err != nil {
			return fmt.Errorf("copy to %s: %w", target, err)
		}
	}
	if err := importConfig(importPath); err != nil {
		return err
	}

	xmlPath := filepath.Join(os.TempDir(), "advntp-task.xml")
	if err := utf16File(xmlPath, fmt.Sprintf(taskXML, xmlEscape(target))); err != nil {
		return err
	}
	defer os.Remove(xmlPath)
	if out, err := run("schtasks", "/Create", "/F", "/TN", taskName, "/XML", xmlPath); err != nil {
		return fmt.Errorf("schtasks create: %v: %s", err, out)
	}

	// Take over from Windows Time: stopped, disabled, no triggers, no sync, tasks off.
	lockWindowsTime(true)
	if out, err := run("schtasks", "/Run", "/TN", taskName); err != nil {
		return fmt.Errorf("start task: %v: %s", err, out)
	}
	fmt.Println("Installed: Advanced Time Client now keeps this PC's clock (Windows Time is disabled and kept off).")
	return nil
}

func uninstallService() error {
	if !isAdmin() {
		return errors.New("run this as Administrator")
	}
	_, _ = run("schtasks", "/End", "/TN", taskName)
	_, _ = run("schtasks", "/Delete", "/F", "/TN", taskName)
	resetRate()
	restoreClockFormat(true)
	unlockWindowsTime() // back to how Windows Time was before

	fmt.Println("Removed: Windows Time is back in charge. (Registration kept in", systemDir(), ")")
	return nil
}

func importConfig(src string) error {
	if src == "" {
		return nil
	}
	dst := filepath.Join(systemDir(), "client.json")
	if _, err := os.Stat(src); err != nil {
		return nil // nothing to import
	}
	if err := os.MkdirAll(systemDir(), 0o755); err != nil {
		return err
	}
	return copyFile(src, dst)
}

// secureSystemDir limits the data folder in ProgramData, which by default
// lets every local user read files and add new ones there: only SYSTEM and
// Administrators may use it, except that users can read agent.token (the
// desktop app shows status with it). The device key in client.json and the
// folders pushed updates are unpacked into are then out of their reach.
func secureSystemDir() {
	dir := systemDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	const system, admins, users = "*S-1-5-18", "*S-1-5-32-544", "*S-1-5-32-545"
	if out, err := run("icacls", dir, "/inheritance:r", "/grant:r",
		system+":(OI)(CI)F", admins+":(OI)(CI)F", users+":(RX)", "/Q"); err != nil {
		log.Printf("could not limit access to %s: %v %s", dir, err, out)
		return
	}
	_, _ = run("icacls", filepath.Join(dir, "*"), "/reset", "/T", "/C", "/Q") // files: folder's rules only
	if _, err := os.Stat(filepath.Join(dir, "agent.token")); err == nil {
		_, _ = run("icacls", filepath.Join(dir, "agent.token"), "/grant", users+":(R)", "/Q")
	}
}
