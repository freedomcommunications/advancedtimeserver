package ntp

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/subtle"
	"errors"
)

// AES-SIV-CMAC-256 (RFC 5297), the AEAD that NTS uses (RFC 8915, AEAD
// algorithm 15). The 32-byte key is two AES-128 keys: K1 for the S2V/CMAC
// half, K2 for the CTR half. The Go standard library has no SIV mode, so it
// is built here on the CMAC above.

const sivKeyLen = 32

// s2v is RFC 5297's string-to-vector over the associated data and plaintext.
func s2v(k1 []byte, ad [][]byte, p []byte) []byte {
	zero := make([]byte, 16)
	d, _ := CMAC(k1, zero)
	for _, a := range ad {
		m, _ := CMAC(k1, a)
		d = dbl(d)
		subtle.XORBytes(d, d, m)
	}
	var t []byte
	if len(p) >= 16 {
		t = append([]byte(nil), p...)
		subtle.XORBytes(t[len(t)-16:], t[len(t)-16:], d)
	} else {
		t = make([]byte, 16)
		copy(t, p)
		t[len(p)] = 0x80
		subtle.XORBytes(t, t, dbl(d))
	}
	v, _ := CMAC(k1, t)
	return v
}

func sivCTR(k2, v, in []byte) []byte {
	q := append([]byte(nil), v...)
	q[8] &= 0x7f // RFC 5297: clear bits 31 and 63 of the counter
	q[12] &= 0x7f
	blk, _ := aes.NewCipher(k2)
	out := make([]byte, len(in))
	cipher.NewCTR(blk, q).XORKeyStream(out, in)
	return out
}

// SIVSeal returns V || ciphertext.
func SIVSeal(key []byte, ad [][]byte, p []byte) ([]byte, error) {
	if len(key) != sivKeyLen {
		return nil, errors.New("AES-SIV-CMAC-256 needs a 32-byte key")
	}
	v := s2v(key[:16], ad, p)
	return append(v, sivCTR(key[16:], v, p)...), nil
}

// SIVOpen checks and decrypts V || ciphertext.
func SIVOpen(key []byte, ad [][]byte, c []byte) ([]byte, error) {
	if len(key) != sivKeyLen || len(c) < 16 {
		return nil, errors.New("bad AES-SIV input")
	}
	v := c[:16]
	p := sivCTR(key[16:], v, c[16:])
	if subtle.ConstantTimeCompare(v, s2v(key[:16], ad, p)) != 1 {
		return nil, errors.New("authentication failed")
	}
	return p, nil
}
