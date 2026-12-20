//go:build darwin

package main

import (
	"errors"
	"fmt"
	"os/exec"
	"os/user"
	"strings"
)

// Pushed updates and reboots on a Mac (system time client only).

func bootID() string {
	out, _ := exec.Command("sysctl", "-n", "kern.boottime").Output()
	return strings.TrimSpace(string(out))
}

// checkComputerLogin: the login typed on the server's website must be a real
// administrator account on this Mac (macOS checks the password itself).
func checkComputerLogin(username, password string) error {
	if username == "" || password == "" || strings.ContainsAny(username, "\x00\n/: ") {
		return errors.New("enter this Mac's administrator username and password")
	}
	if _, err := user.Lookup(username); err != nil {
		return fmt.Errorf("there's no user %q on this Mac", username)
	}
	// dscl checks the password against the local directory without logging in.
	if out, err := exec.Command("dscl", "/Local/Default", "-authonly", username, password).CombinedOutput(); err != nil {
		_ = out
		return errors.New("wrong password for " + username + " on this Mac")
	}
	out, _ := exec.Command("dsmemberutil", "checkmembership", "-U", username, "-G", "admin").Output()
	if !strings.Contains(string(out), "is a member") {
		return fmt.Errorf("%s isn't an administrator on this Mac", username)
	}
	return nil
}

// replaceProgram puts newBin in place of exe (the old one is kept as exe.old).
func replaceProgram(exe, newBin string) error {
	if err := copyFile(exe, exe+".old", 0o755); err != nil {
		return err
	}
	return copyFile(newBin, exe, 0o755)
}

// restartService asks launchd to restart us (it kills this process).
func restartService() error {
	return exec.Command("launchctl", "kickstart", "-k", "system/"+macLabel).Start()
}

func rebootComputer() error {
	if out, err := exec.Command("shutdown", "-r", "now").CombinedOutput(); err != nil {
		return fmt.Errorf("%v %s", err, out)
	}
	return nil
}
