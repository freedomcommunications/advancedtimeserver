//go:build !darwin && !windows

package main

import "errors"

func installServiceMac(string) error { return errors.New("macOS only") }
func uninstallServiceMac() error     { return errors.New("macOS only") }
