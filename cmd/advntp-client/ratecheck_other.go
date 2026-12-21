//go:build !windows

package main

import "time"

// checkRateDirection: Linux (adjtimex) and macOS (adjtime) have well-defined
// clock-rate controls, so there is nothing to check.
func checkRateDirection(offset func() (time.Duration, error), dir string) string { return "" }
