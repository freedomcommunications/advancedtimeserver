//go:build !linux && !windows && !darwin

package main

import "errors"

var errNoRemote = errors.New("pushed updates aren't supported on this OS")

func bootID() string                                     { return "" }
func checkComputerLogin(username, password string) error { return errNoRemote }
func replaceProgram(exe, newBin string) error            { return errNoRemote }
func restartService() error                              { return errNoRemote }
func rebootComputer() error                              { return errNoRemote }
