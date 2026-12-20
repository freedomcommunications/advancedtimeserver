//go:build linux || darwin || freebsd || openbsd || netbsd

package main

import (
	"syscall"
	"time"
)

// setClock steps the system clock by offset (requires root).
func setClock(offset time.Duration) error {
	tv := syscall.NsecToTimeval(time.Now().Add(offset).UnixNano())
	return syscall.Settimeofday(&tv)
}
