package main

import (
	"sync"
	"time"
)

// The last time the OS time-service guard had to step in, shown on the
// server's Dashboard (as the client's message) for an hour.
var guard struct {
	sync.Mutex
	msg string
	at  time.Time
}

func setGuardNote(msg string) {
	guard.Lock()
	guard.msg, guard.at = msg, time.Now()
	guard.Unlock()
}

func guardNote() string {
	guard.Lock()
	defer guard.Unlock()
	if guard.msg == "" || time.Since(guard.at) > time.Hour {
		return ""
	}
	return guard.msg
}
