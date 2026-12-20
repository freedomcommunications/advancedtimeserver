//go:build !windows && !linux && !darwin

package main

func osClockFormat(want, system bool, b clockBackup) string { return "" }
