//go:build darwin || freebsd || openbsd || netbsd

package main

import (
	"syscall"
	"time"
)

// macOS / BSD: no frequency control, so each update asks adjtime() to slew
// the clock by rate·tau over the coming interval (it slews at up to 500 ppm).

// maxRate: the most the client corrects (macOS adjtime slews at ~500 ppm).
const maxRate = 500e-6

func setRate(rate, tau float64) error {
	tv := syscall.NsecToTimeval(int64(rate * tau * float64(time.Second)))
	return syscall.Adjtime(&tv, nil)
}

func currentRate() (float64, bool) { return 0, false }

func resetRate() {}
