//go:build windows

package main

import (
	"errors"
	"math"
	"syscall"
	"unsafe"
)

// Windows: the clock advances by "adjustment" for every "increment" of real
// time, so adjustment = increment·(1+rate) makes it run fast/slow by rate.
//
// SetSystemTimeAdjustmentPrecise (Windows 10+) is exported by kernelbase.dll
// (not kernel32 on every build); the classic SetSystemTimeAdjustment in
// kernel32 works everywhere, with steps of about 6 ppm.

// maxRate: the most the client corrects (drift + phase). Windows can run the
// clock much further off its nominal rate than the 500 ppm Linux allows, and
// some boards (e.g. a LattePanda at ~1000 ppm) need it.
const maxRate = 3000e-6

var (
	kernelbase           = syscall.NewLazyDLL("kernelbase.dll")
	procGetAdjPreciseK32 = kernel32.NewProc("GetSystemTimeAdjustmentPrecise")
	procSetAdjPreciseK32 = kernel32.NewProc("SetSystemTimeAdjustmentPrecise")
	procGetAdjPreciseKB  = kernelbase.NewProc("GetSystemTimeAdjustmentPrecise")
	procSetAdjPreciseKB  = kernelbase.NewProc("SetSystemTimeAdjustmentPrecise")
	procGetAdjLegacy     = kernel32.NewProc("GetSystemTimeAdjustment")
	procSetAdjLegacy     = kernel32.NewProc("SetSystemTimeAdjustment")
)

type adjAPI struct {
	get, set *syscall.LazyProc
	precise  bool // 64-bit values (Precise) or 32-bit (classic)
}

// clockAPI picks the best clock-rate API this Windows has.
func clockAPI() (adjAPI, error) {
	for _, a := range []adjAPI{
		{procGetAdjPreciseK32, procSetAdjPreciseK32, true},
		{procGetAdjPreciseKB, procSetAdjPreciseKB, true},
		{procGetAdjLegacy, procSetAdjLegacy, false},
	} {
		if a.get.Find() == nil && a.set.Find() == nil {
			return a, nil
		}
	}
	return adjAPI{}, errors.New("this Windows has no clock-rate API")
}

func (a adjAPI) read() (adj, inc uint64, disabled bool, err error) {
	var d int32
	var r uintptr
	var e error
	if a.precise {
		r, _, e = a.get.Call(uintptr(unsafe.Pointer(&adj)), uintptr(unsafe.Pointer(&inc)), uintptr(unsafe.Pointer(&d)))
	} else {
		var adj32, inc32 uint32
		r, _, e = a.get.Call(uintptr(unsafe.Pointer(&adj32)), uintptr(unsafe.Pointer(&inc32)), uintptr(unsafe.Pointer(&d)))
		adj, inc = uint64(adj32), uint64(inc32)
	}
	if r == 0 {
		return 0, 0, false, e
	}
	return adj, inc, d != 0, nil
}

func (a adjAPI) write(adj uint64, disable bool) error {
	dis := uintptr(0)
	if disable {
		dis = 1
	}
	if !a.precise {
		adj = uint64(uint32(adj))
	}
	if r, _, e := a.set.Call(uintptr(adj), dis); r == 0 {
		return e
	}
	return nil
}

func setRate(rate, tau float64) error {
	enableSystemtimePrivilege()
	a, err := clockAPI()
	if err != nil {
		return err
	}
	_, inc, _, err := a.read()
	if err != nil {
		return err
	}
	if inc == 0 {
		return errors.New("clock increment unknown")
	}
	return a.write(uint64(math.Round(float64(inc)*(1+rate))), false)
}

func currentRate() (float64, bool) {
	a, err := clockAPI()
	if err != nil {
		return 0, false
	}
	adj, inc, disabled, err := a.read()
	if err != nil || disabled || inc == 0 {
		return 0, false
	}
	return float64(adj)/float64(inc) - 1, true
}

// resetRate gives the clock rate back to Windows (normal speed / Windows Time).
func resetRate() {
	enableSystemtimePrivilege()
	if a, err := clockAPI(); err == nil {
		_ = a.write(0, true)
	}
}
