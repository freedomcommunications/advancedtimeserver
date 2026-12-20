//go:build linux

package main

import "syscall"

// Linux: the kernel clock frequency (adjtimex ADJ_FREQUENCY, in ppm·2^16).
// The kernel's own PLL is turned off (we run the loop), and the clock is marked
// synchronized so the kernel also keeps the hardware clock (RTC) updated.

const (
	adjFrequency = 0x0002
	adjMaxError  = 0x0004
	adjEstError  = 0x0008
	adjStatus    = 0x0010
	staUnsync    = 0x0040
)

func setI[T ~int32 | ~int64](p *T, v int64) { *p = T(v) }

// maxRate: the Linux kernel's frequency correction limit (±500 ppm).
const maxRate = 500e-6

func setRate(rate, tau float64) error {
	var tx syscall.Timex
	tx.Modes = adjFrequency | adjStatus | adjMaxError | adjEstError
	setI(&tx.Freq, int64(rate*1e6*65536))
	tx.Status = 0             // no kernel PLL, clear STA_UNSYNC
	setI(&tx.Maxerror, 10000) // µs
	setI(&tx.Esterror, 1000)  // µs
	_, err := syscall.Adjtimex(&tx)
	return err
}

func currentRate() (float64, bool) {
	var tx syscall.Timex
	if _, err := syscall.Adjtimex(&tx); err != nil {
		return 0, false
	}
	return float64(tx.Freq) / 65536 / 1e6, true
}

func resetRate() {
	var tx syscall.Timex
	tx.Modes = adjFrequency | adjStatus
	tx.Status = staUnsync
	_, _ = syscall.Adjtimex(&tx)
}
