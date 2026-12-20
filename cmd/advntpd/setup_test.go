package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestSetupScriptSyntax(t *testing.T) {
	c := exec.Command("bash", "-n", "-c", systemSetupScript)
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

func TestRequestSystemSetup(t *testing.T) {
	d := t.TempDir()
	askSystemSetup(d)
	if _, err := os.Stat(filepath.Join(d, "updates", "ready")); err != nil {
		t.Fatal("no ready trigger")
	}
	os.Remove(filepath.Join(d, "updates", "ready"))
	os.WriteFile(filepath.Join(d, "updates", "setup-failed"), nil, 0o644)
	askSystemSetup(d) // failed before: no retry loop
	if _, err := os.Stat(filepath.Join(d, "updates", "ready")); err == nil {
		t.Fatal("retried after failure")
	}
	os.Remove(filepath.Join(d, "updates", "setup-failed"))
	os.WriteFile(setupDoneFile(d), []byte(setupVersion+"\n"), 0o644)
	askSystemSetup(d)
	if _, err := os.Stat(filepath.Join(d, "updates", "ready")); err == nil {
		t.Fatal("asked although done")
	}
}
