package keys

import (
	"bytes"
	"testing"

	"github.com/you/advntp/internal/ntp"
)

func TestDerive(t *testing.T) {
	m := NewMaster()
	a, _ := DeriveClientKey(m, "c1", 1, ntp.AES256)
	a2, _ := DeriveClientKey(m, "c1", 1, ntp.AES256)
	b, _ := DeriveClientKey(m, "c1", 2, ntp.AES256)
	c, _ := DeriveClientKey(m, "c2", 1, ntp.AES256)
	d, _ := DeriveClientKey(NewMaster(), "c1", 1, ntp.AES256)
	if len(a) != 32 || !bytes.Equal(a, a2) {
		t.Fatal("derivation not deterministic / wrong length")
	}
	if bytes.Equal(a, b) || bytes.Equal(a, c) || bytes.Equal(a, d) {
		t.Fatal("different inputs gave the same key")
	}
	if k, _ := DeriveClientKey(m, "c1", 1, ntp.AES128); len(k) != 16 {
		t.Fatal("AES128 key length")
	}
	if _, err := DeriveClientKey([]byte("short"), "c1", 1, ntp.AES256); err == nil {
		t.Fatal("short master accepted")
	}
}

func TestDeviceDelivery(t *testing.T) {
	priv, pub, err := NewEphemeral()
	if err != nil || !ValidPublic(pub) {
		t.Fatal(err)
	}
	s, err := SealToDevice(pub, "dev1", []byte("secret key"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := OpenOnDevice(priv, "dev1", s)
	if err != nil || string(p) != "secret key" {
		t.Fatalf("open: %v %q", err, p)
	}
	if _, err := OpenOnDevice(priv, "dev2", s); err == nil {
		t.Fatal("opened with wrong client id")
	}
	other, _, _ := NewEphemeral()
	if _, err := OpenOnDevice(other, "dev1", s); err == nil {
		t.Fatal("opened with another device's private key")
	}
}

func TestRekeyAndSign(t *testing.T) {
	cur := Random(32)
	s, _ := SealWithKey(cur, "dev1", []byte("next"))
	if p, err := OpenWithKey(cur, "dev1", s); err != nil || string(p) != "next" {
		t.Fatal("rekey open failed")
	}
	if _, err := OpenWithKey(Random(32), "dev1", s); err == nil {
		t.Fatal("rekey opened with wrong key")
	}
	sig := Sign(cur, "checkin", "dev1", "123")
	if !VerifySig(cur, sig, "checkin", "dev1", "123") || VerifySig(cur, sig, "checkin", "dev1", "124") || VerifySig(Random(32), sig, "checkin", "dev1", "123") {
		t.Fatal("signature check wrong")
	}
}
