//go:build !linux && !windows && !darwin

package main

func osTimeGuard() {}

func lockLinuxTime(bool) []string { return nil }
func unlockLinuxTime()            {}
