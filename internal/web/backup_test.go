package web

import (
	"strings"
	"testing"
)

func TestBackupRoundTrip(t *testing.T) {
	b := backupBundle{Format: 1, Server: "x", Files: map[string][]byte{"state.json": []byte(`{"a":1}`), "key.pem": []byte("secret")}}
	data, err := sealBackup(b, "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "secret") {
		t.Fatal("backup is not encrypted")
	}
	got, err := openBackup(data, "correct horse battery")
	if err != nil || string(got.Files["key.pem"]) != "secret" {
		t.Fatalf("round trip: %v", err)
	}
	if _, err := openBackup(data, "wrong password!!"); err == nil || !strings.Contains(err.Error(), "wrong backup password") {
		t.Fatalf("wrong password accepted: %v", err)
	}
	bad := append([]byte(nil), data...)
	bad[len(backupMagic)+3] ^= 1 // salt (authenticated header) changed
	if _, err := openBackup(bad, "correct horse battery"); err == nil {
		t.Fatal("tampered header accepted")
	}
	if _, err := openBackup([]byte("hello"), "x"); err == nil {
		t.Fatal("garbage accepted")
	}
}
