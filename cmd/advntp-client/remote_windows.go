//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

var (
	procLogonUser            = advapi32.NewProc("LogonUserW")
	procDuplicateToken       = advapi32.NewProc("DuplicateToken")
	procCheckTokenMembership = advapi32.NewProc("CheckTokenMembership")
	procAllocAndInitSid      = advapi32.NewProc("AllocateAndInitializeSid")
	procFreeSid              = advapi32.NewProc("FreeSid")
	procGetTickCount64       = kernel32.NewProc("GetTickCount64")
	procGetTokenInformation  = advapi32.NewProc("GetTokenInformation")
)

// bootID: the boot time, to the minute (changes after every reboot).
func bootID() string {
	ms, _, _ := procGetTickCount64.Call()
	return time.Now().Add(-time.Duration(ms) * time.Millisecond).UTC().Truncate(time.Minute).Format(time.RFC3339)
}

// checkComputerLogin checks username/password against this computer's
// accounts (LogonUser) and that the account is in Administrators.
// "name", ".\name" (local), "DOMAIN\name" and "name@domain" all work.
func checkComputerLogin(username, password string) error {
	if username == "" || password == "" {
		return errors.New("no username or password")
	}
	domain := "."
	if i := strings.IndexByte(username, '\\'); i >= 0 {
		domain, username = username[:i], username[i+1:]
	} else if strings.Contains(username, "@") {
		domain = ""
	}
	u, _ := syscall.UTF16PtrFromString(username)
	p, _ := syscall.UTF16PtrFromString(password)
	var d *uint16
	if domain != "" {
		d, _ = syscall.UTF16PtrFromString(domain)
	}
	const logonInteractive, providerDefault = 2, 0
	var tok syscall.Handle
	if r, _, e := procLogonUser.Call(uintptr(unsafe.Pointer(u)), uintptr(unsafe.Pointer(d)), uintptr(unsafe.Pointer(p)),
		logonInteractive, providerDefault, uintptr(unsafe.Pointer(&tok))); r == 0 {
		if errno, ok := e.(syscall.Errno); ok && errno == 1326 {
			return errors.New("wrong username or password (use the account password, not a PIN)")
		}
		return fmt.Errorf("login failed: %v", e)
	}
	defer syscall.CloseHandle(tok)
	// With UAC an administrator's login gets a reduced token; its full token is
	// the "linked" one. The account is an admin if either is in Administrators.
	if isAdminToken(tok) {
		return nil
	}
	const tokenLinkedToken = 19
	var linked syscall.Handle
	var n uint32
	if r, _, _ := procGetTokenInformation.Call(uintptr(tok), tokenLinkedToken, uintptr(unsafe.Pointer(&linked)), unsafe.Sizeof(linked), uintptr(unsafe.Pointer(&n))); r != 0 {
		defer syscall.CloseHandle(linked)
		if isAdminToken(linked) {
			return nil
		}
	}
	return errors.New("that account isn't an administrator on this computer")
}

// isAdminToken: is the token's user in BUILTIN\Administrators (S-1-5-32-544)?
func isAdminToken(tok syscall.Handle) bool {
	const securityIdentification = 1
	var imp syscall.Handle
	if r, _, _ := procDuplicateToken.Call(uintptr(tok), securityIdentification, uintptr(unsafe.Pointer(&imp))); r == 0 {
		return false
	}
	defer syscall.CloseHandle(imp)
	ntAuthority := [6]byte{0, 0, 0, 0, 0, 5}
	var sid uintptr
	if r, _, _ := procAllocAndInitSid.Call(uintptr(unsafe.Pointer(&ntAuthority)), 2, 32, 544, 0, 0, 0, 0, 0, 0, uintptr(unsafe.Pointer(&sid))); r == 0 {
		return false
	}
	defer procFreeSid.Call(sid)
	var member int32
	if r, _, _ := procCheckTokenMembership.Call(uintptr(imp), sid, uintptr(unsafe.Pointer(&member))); r == 0 {
		return false
	}
	return member != 0
}

// replaceProgram: a running .exe can't be overwritten but can be renamed,
// so the old one moves to .old and the new one takes its place.
func replaceProgram(exe, newBin string) error {
	old := exe + ".old"
	_ = os.Remove(old)
	if err := os.Rename(exe, old); err != nil {
		return err
	}
	if err := copyFile(newBin, exe); err != nil {
		_ = os.Rename(old, exe)
		return err
	}
	return nil
}

// restartService starts the task again a few seconds after this process exits.
func restartService() error {
	const detached, newGroup, breakaway = 0x00000008, 0x00000200, 0x01000000
	start := func(flags uint32) error {
		c := exec.Command("cmd.exe", "/c", "ping -n 4 127.0.0.1 >nul & schtasks /Run /TN "+taskName)
		c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: flags}
		return c.Start()
	}
	if err := start(detached | newGroup | breakaway); err != nil {
		if err := start(detached | newGroup); err != nil {
			return fmt.Errorf("restart: %v", err)
		}
	}
	go func() { time.Sleep(500 * time.Millisecond); os.Exit(0) }()
	return nil
}

func rebootComputer() error {
	out, err := exec.Command("shutdown", "/r", "/t", "10", "/c", "Advanced Time Server: reboot requested by the time server admin").CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v %s", err, out)
	}
	return nil
}
