//go:build linux

package main

import (
	"fmt"
	"log"
	"os"
	"strings"
	"time"
)

// Linux lockdown: Advanced Time Client must be the only thing setting the
// clock. Every other time service is stopped, disabled and *masked* (linked to
// /dev/null), so nothing can start it again — not "timedatectl set-ntp true",
// not a package upgrade, not another unit that wants it. Uninstall unmasks
// them and turns back on the ones that were on before.
//
//	/etc/advntp/masked-services    what we masked (uninstall unmasks these)
//	/etc/advntp/disabled-services  what was enabled before (uninstall re-enables)

const maskedList = "/etc/advntp/masked-services"

var otherTimeServices = []string{"systemd-timesyncd", "chrony", "chronyd", "ntp", "ntpd", "ntpsec", "openntpd"}

// unitInfo returns the unit's real name (aliases like chronyd→chrony resolve),
// its load state (loaded | masked | not-found) and whether it is active.
func unitInfo(name string) (id, load string, active bool) {
	out, _ := sh("systemctl", "show", "-p", "Id", "-p", "LoadState", "-p", "ActiveState", name+".service")
	for _, l := range strings.Split(out, "\n") {
		k, v, _ := strings.Cut(l, "=")
		switch k {
		case "Id":
			id = strings.TrimSuffix(v, ".service")
		case "LoadState":
			load = v
		case "ActiveState":
			active = v == "active" || v == "activating" || v == "reloading"
		}
	}
	if id == "" {
		id = name
	}
	return
}

// lockLinuxTime stops, disables and masks every other time service. It
// returns what it had to change ("" changes = already locked down).
func lockLinuxTime(verbose bool) []string {
	var changed []string
	seen := map[string]bool{}
	for _, name := range otherTimeServices {
		id, load, active := unitInfo(name)
		if seen[id] || load == "not-found" || load == "" {
			continue
		}
		seen[id] = true
		if load == "masked" && !active {
			continue
		}
		if st, _ := sh("systemctl", "is-enabled", id); st == "enabled" || st == "enabled-runtime" {
			rememberIn(disabledList, id)
		}
		if id == "systemd-timesyncd" {
			_, _ = sh("timedatectl", "set-ntp", "false")
		}
		_, _ = sh("systemctl", "stop", id)
		_, _ = sh("systemctl", "disable", id)
		what := "stopped"
		if load != "masked" {
			if out, err := sh("systemctl", "mask", id); err == nil {
				rememberIn(maskedList, id)
				what = "stopped and blocked"
			} else {
				log.Printf("time lockdown: can't mask %s: %s (left disabled)", id, out)
				what = "stopped and disabled"
			}
		}
		changed = append(changed, id)
		if verbose {
			fmt.Println(what, id)
		}
	}
	return changed
}

// unlockLinuxTime undoes lockLinuxTime (uninstall).
func unlockLinuxTime() {
	if b, err := os.ReadFile(maskedList); err == nil {
		for _, svc := range strings.Fields(string(b)) {
			_, _ = sh("systemctl", "unmask", svc)
			fmt.Println("unblocked", svc)
		}
		_ = os.Remove(maskedList)
	}
	_, _ = sh("systemctl", "daemon-reload")
	if b, err := os.ReadFile(disabledList); err == nil {
		for _, svc := range strings.Fields(string(b)) {
			if svc == "systemd-timesyncd" {
				continue // timedatectl below turns it back on
			}
			_, _ = sh("systemctl", "enable", "--now", svc)
			fmt.Println("re-enabled", svc)
		}
		_ = os.Remove(disabledList)
	}
	_, _ = sh("timedatectl", "set-ntp", "true")
}

// osTimeGuard runs in the system agent: right away and then every minute it
// re-applies the lockdown, in case someone unmasked or reinstalled a time
// service. Anything it had to fix shows on the Dashboard for an hour.
func osTimeGuard() {
	first := true
	for {
		if fixed := lockLinuxTime(false); len(fixed) > 0 {
			verb := "had been switched back on — blocked it again"
			if first {
				verb = "blocked so only Advanced Time Client sets the clock"
			}
			msg := fmt.Sprintf("%s: %s %s", time.Now().Format("15:04"), strings.Join(fixed, ", "), verb)
			log.Print(msg)
			if !first {
				setGuardNote(msg)
			}
		}
		first = false
		time.Sleep(time.Minute)
	}
}

func rememberIn(file, svc string) {
	b, _ := os.ReadFile(file)
	for _, s := range strings.Fields(string(b)) {
		if s == svc {
			return
		}
	}
	_ = os.MkdirAll("/etc/advntp", 0o755)
	_ = os.WriteFile(file, append(b, []byte(svc+"\n")...), 0o644)
}
