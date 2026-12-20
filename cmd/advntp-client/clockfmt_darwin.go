//go:build darwin

package main

import (
	"os/exec"
	"os/user"
	"strings"
)

// Mac: AppleICUForce24HourTime makes apps show 24-hour time; Show24Hour is the
// menu-bar clock, drawn by Control Center (restarted to pick it up). These are
// per-user settings: the app agent changes its own user's; the system time
// client (root) changes the signed-in user's (whoever is at the screen), and
// remembers the originals per user.

var macClock24 = [][2]string{
	{"-g", "AppleICUForce24HourTime"},
	{"com.apple.menuextra.clock", "Show24Hour"},
}

// consoleUser: who is signed in at the screen ("" if nobody / login window).
func consoleUser() (name, uid string) {
	out, _ := exec.Command("stat", "-f", "%Su", "/dev/console").Output()
	name = strings.TrimSpace(string(out))
	if name == "" || name == "root" || name == "loginwindow" {
		return "", ""
	}
	u, err := user.Lookup(name)
	if err != nil {
		return "", ""
	}
	return name, u.Uid
}

// asUser runs a command as that user (in their session if they're signed in).
func asUser(name, uid string, args ...string) *exec.Cmd {
	if name == "" {
		return exec.Command(args[0], args[1:]...)
	}
	if uid != "" {
		return exec.Command("launchctl", append([]string{"asuser", uid, "sudo", "-u", name}, args...)...)
	}
	return exec.Command("sudo", append([]string{"-u", name}, args...)...)
}

func osClockFormat(want, system bool, b clockBackup) string {
	type target struct{ name, uid string }
	var users []target
	if system {
		if want {
			if n, uid := consoleUser(); n != "" {
				users = append(users, target{n, uid})
			}
		} else { // restore everyone we changed
			for loc := range b {
				if n, _, ok := strings.Cut(loc, "|"); ok {
					uid := ""
					if cn, cuid := consoleUser(); cn == n {
						uid = cuid
					}
					users = append(users, target{n, uid})
				}
			}
		}
	} else {
		users = append(users, target{"", ""}) // the app's own user
	}
	changed := false
	for _, t := range users {
		for _, v := range macClock24 {
			loc := v[0]
			if system {
				loc = t.name + "|" + v[0]
			}
			out, err := asUser(t.name, t.uid, "defaults", "read", v[0], v[1]).Output()
			cur := strings.TrimSpace(string(out))
			if want {
				if err == nil && cur == "1" {
					continue
				}
				if err == nil {
					o := cur
					b.remember(loc, v[1], &o)
				} else {
					b.remember(loc, v[1], nil)
				}
				_ = asUser(t.name, t.uid, "defaults", "write", v[0], v[1], "-bool", "true").Run()
				changed = true
				continue
			}
			orig, ok := b[loc][v[1]]
			if !ok {
				continue
			}
			if orig == nil {
				_ = asUser(t.name, t.uid, "defaults", "delete", v[0], v[1]).Run()
			} else {
				_ = asUser(t.name, t.uid, "defaults", "write", v[0], v[1], "-bool", map[bool]string{true: "true", false: "false"}[*orig == "1"]).Run()
			}
			delete(b[loc], v[1])
			if len(b[loc]) == 0 {
				delete(b, loc)
			}
			changed = true
		}
		if changed {
			_ = asUser(t.name, t.uid, "killall", "ControlCenter").Run() // menu-bar clock picks up the change
		}
	}
	if !changed {
		return ""
	}
	if want {
		return "24-hour clock set (menu bar and apps)"
	}
	return "original clock format restored"
}
