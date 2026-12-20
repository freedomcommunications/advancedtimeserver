package ntp

import (
	"bytes"
	"encoding/hex"
	"testing"
	"time"
)

func unhex(s string) []byte { b, _ := hex.DecodeString(s); return b }

// RFC 4493 section 4 test vectors (AES-128).
func TestCMACRFC4493(t *testing.T) {
	key := unhex("2b7e151628aed2a6abf7158809cf4f3c")
	msg := unhex("6bc1bee22e409f96e93d7e117393172aae2d8a571e03ac9c9eb76fac45af8e5130c81c46a35ce411e5fbc1191a0a52eff69f2445df4f9b17ad2b417be66c3710")
	cases := []struct {
		n    int
		want string
	}{
		{0, "bb1d6929e95937287fa37d129b756746"},
		{16, "070a16b46b4d4144f79bdd9dd04a287c"},
		{40, "dfa66747de9ae63030ca32611497c827"},
		{64, "51f0bebf7e3b9d92fc49741779363cfe"},
	}
	for _, c := range cases {
		got, err := CMAC(key, msg[:c.n])
		if err != nil || hex.EncodeToString(got) != c.want {
			t.Errorf("len %d: got %x want %s (err %v)", c.n, got, c.want, err)
		}
	}
}

// NIST SP 800-38B AES-256 example (Example 9/10/12).
func TestCMACAES256(t *testing.T) {
	key := unhex("603deb1015ca71be2b73aef0857d77811f352c073b6108d72d9810a30914dff4")
	msg := unhex("6bc1bee22e409f96e93d7e117393172aae2d8a571e03ac9c9eb76fac45af8e5130c81c46a35ce411e5fbc1191a0a52eff69f2445df4f9b17ad2b417be66c3710")
	for n, want := range map[int]string{0: "028962f61b7bf89efc6b551f4667d983", 16: "28a7023f452e8f82bd4bf28d8c37c35c", 64: "e1992190549f6ed5696a2c056c315410"} {
		got, _ := CMAC(key, msg[:n])
		if hex.EncodeToString(got) != want {
			t.Errorf("AES-256 len %d: got %x want %s", n, got, want)
		}
	}
}

func TestSignVerifyAllTypes(t *testing.T) {
	for _, kt := range []KeyType{AES256, AES128, SHA1, MD5} {
		key := bytes.Repeat([]byte{7}, kt.KeyLen())
		p := &Packet{Version: 4, Mode: ModeClient, XmitTime: ToNTP(time.Now())}
		raw := Sign(kt, key, 1234, p.Marshal())
		_, mac, err := Parse(raw)
		if err != nil || mac == nil || mac.KeyID != 1234 {
			t.Fatalf("%s: parse failed", kt)
		}
		if !Verify(kt, key, raw, mac) {
			t.Fatalf("%s: verify failed", kt)
		}
		raw[10] ^= 1
		if Verify(kt, key, raw, mac) {
			t.Fatalf("%s: tampered packet verified", kt)
		}
	}
}
