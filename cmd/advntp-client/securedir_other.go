//go:build !windows

package main

// secureSystemDir: on Linux and macOS the system folder is created
// root-owned with 0755 and the key file 0600, so there is nothing to do.
func secureSystemDir() {}
