package main

import (
	"strings"
	"testing"
)

func TestSystemAgentNeedsComputerAdmin(t *testing.T) {
	app := &Agent{system: false}
	if err := app.checkAdmin(adminLogin{}); err != nil {
		t.Fatalf("app agent should not ask: %v", err)
	}
	sys := &Agent{system: true}
	if err := sys.checkAdmin(adminLogin{}); err != errAdminNeeded {
		t.Fatalf("want errAdminNeeded, got %v", err)
	}
	bad := adminLogin{AdminUser: "no-such-user-xyz", AdminPassword: "x"}
	for i := 0; i < 5; i++ {
		if err := sys.checkAdmin(bad); err == nil {
			t.Fatal("bad login accepted")
		}
	}
	if err := sys.checkAdmin(bad); err == nil || !strings.Contains(err.Error(), "too many") {
		t.Fatalf("want lockout after 5 wrong logins, got %v", err)
	}
}
