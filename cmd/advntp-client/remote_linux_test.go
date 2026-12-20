//go:build linux

package main

import (
	"os"
	"testing"
)

// Opt-in (needs root and real accounts):
//
//	ADVNTP_LOGIN_TEST="admin:adminpass:plain:plainpass" go test -run ComputerLogin ./cmd/advntp-client
func TestComputerLogin(t *testing.T) {
	v := os.Getenv("ADVNTP_LOGIN_TEST")
	if v == "" || os.Geteuid() != 0 {
		t.Skip("set ADVNTP_LOGIN_TEST and run as root")
	}
	var a [4]string
	for i, j := 0, 0; i < len(v) && j < 4; i++ {
		if v[i] == ':' {
			j++
			continue
		}
		a[j] += string(v[i])
	}
	if err := checkComputerLogin(a[0], a[1]); err != nil {
		t.Errorf("admin with right password: %v", err)
	}
	if err := checkComputerLogin(a[0], a[1]+"x"); err == nil {
		t.Error("wrong password accepted")
	}
	if err := checkComputerLogin(a[2], a[3]); err == nil {
		t.Error("non-admin accepted")
	} else {
		t.Log("non-admin:", err)
	}
	if err := checkComputerLogin("-root", "x"); err == nil {
		t.Error("option-like user name accepted")
	}
}
