//go:build darwin

package main

import (
	"fmt"
	"log"
	"strings"
	"time"
)

// osTimeGuard (Mac system agent): every minute, make sure Apple's network
// time is still off; switch it off again and report it if it came back on
// (e.g. someone ticked "Set time and date automatically").
func osTimeGuard() {
	for first := true; ; first = false {
		if fixed := lockMacTime(); len(fixed) > 0 && !first {
			msg := fmt.Sprintf("%s: %s had been switched back on — switched it off again",
				time.Now().Format("15:04"), strings.Join(fixed, ", "))
			log.Print(msg)
			setGuardNote(msg)
		}
		time.Sleep(time.Minute)
	}
}

func lockLinuxTime(bool) []string { return nil }
func unlockLinuxTime()            {}
