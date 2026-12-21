package ntp

import (
	"bytes"
	"testing"
)

// RFC 5297, appendix A.1 (deterministic authenticated encryption)
func TestSIVRFC5297(t *testing.T) {
	key := unhex("fffefdfcfbfaf9f8f7f6f5f4f3f2f1f0f0f1f2f3f4f5f6f7f8f9fafbfcfdfeff")
	ad := unhex("101112131415161718191a1b1c1d1e1f2021222324252627")
	pt := unhex("112233445566778899aabbccddee")
	want := unhex("85632d07c6e8f37f950acd320a2ecc9340c02b9690c4dc04daef7f6afe5c")
	got, err := SIVSeal(key, [][]byte{ad}, pt)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("seal:\n got %x\nwant %x", got, want)
	}
	p, err := SIVOpen(key, [][]byte{ad}, got)
	if err != nil || !bytes.Equal(p, pt) {
		t.Fatalf("open: %v", err)
	}
	got[3] ^= 1
	if _, err := SIVOpen(key, [][]byte{ad}, got); err == nil {
		t.Fatal("tampered tag accepted")
	}
	// empty plaintext (what an NTS request authenticator carries)
	tag, _ := SIVSeal(key, [][]byte{ad, []byte("nonce-0123456789")}, nil)
	if p, err := SIVOpen(key, [][]byte{ad, []byte("nonce-0123456789")}, tag); err != nil || len(p) != 0 {
		t.Fatalf("empty plaintext: %v", err)
	}
	if _, err := SIVOpen(key, [][]byte{ad, []byte("nonce-0123456780")}, tag); err == nil {
		t.Fatal("wrong nonce accepted")
	}
}
