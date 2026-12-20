//go:build windows

package main

import (
	"syscall"
	"time"
	"unsafe"
)

type systemtime struct {
	Year, Month, DayOfWeek, Day, Hour, Minute, Second, Milliseconds uint16
}

var (
	kernel32                  = syscall.NewLazyDLL("kernel32.dll")
	advapi32                  = syscall.NewLazyDLL("advapi32.dll")
	procSetSystemTime         = kernel32.NewProc("SetSystemTime")
	procGetCurrentProcess     = kernel32.NewProc("GetCurrentProcess")
	procOpenProcessToken      = advapi32.NewProc("OpenProcessToken")
	procLookupPrivilegeValue  = advapi32.NewProc("LookupPrivilegeValueW")
	procAdjustTokenPrivileges = advapi32.NewProc("AdjustTokenPrivileges")
)

type luidAndAttributes struct {
	LowPart    uint32
	HighPart   int32
	Attributes uint32
}

type tokenPrivileges struct {
	Count      uint32
	Privileges [1]luidAndAttributes
}

// enableSystemtimePrivilege turns on SeSystemtimePrivilege, which is present
// but disabled by default even for Administrators and SYSTEM.
func enableSystemtimePrivilege() {
	const tokenAdjust, tokenQuery, sePrivilegeEnabled = 0x20, 0x8, 0x2
	proc, _, _ := procGetCurrentProcess.Call()
	var tok syscall.Handle
	if r, _, _ := procOpenProcessToken.Call(proc, tokenAdjust|tokenQuery, uintptr(unsafe.Pointer(&tok))); r == 0 {
		return
	}
	defer syscall.CloseHandle(tok)
	name, _ := syscall.UTF16PtrFromString("SeSystemtimePrivilege")
	var tp tokenPrivileges
	tp.Count = 1
	tp.Privileges[0].Attributes = sePrivilegeEnabled
	if r, _, _ := procLookupPrivilegeValue.Call(0, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&tp.Privileges[0]))); r == 0 {
		return
	}
	procAdjustTokenPrivileges.Call(uintptr(tok), 0, uintptr(unsafe.Pointer(&tp)), 0, 0, 0)
}

// setClock steps the system clock by offset (requires Administrator/SYSTEM).
func setClock(offset time.Duration) error {
	enableSystemtimePrivilege()
	t := time.Now().Add(offset).UTC()
	st := systemtime{
		Year: uint16(t.Year()), Month: uint16(t.Month()), DayOfWeek: uint16(t.Weekday()),
		Day: uint16(t.Day()), Hour: uint16(t.Hour()), Minute: uint16(t.Minute()),
		Second: uint16(t.Second()), Milliseconds: uint16(t.Nanosecond() / 1e6),
	}
	r, _, err := procSetSystemTime.Call(uintptr(unsafe.Pointer(&st)))
	if r == 0 {
		return err
	}
	return nil
}
