// Package keys holds the key handling shared by server and client:
//
//   - client keys are derived from a server master key with HKDF-SHA256, so
//     each device gets its own independent key and the server only has to
//     protect the master keys;
//   - a key is delivered to a device end-to-end encrypted (X25519 + HKDF +
//     AES-256-GCM) on top of TLS, so only that device can read it;
//   - a new key (rotation) is encrypted under the device's current key;
//   - check-ins are signed with HMAC-SHA256 using a sub-key of the device's
//     key, with a timestamp + nonce against replay.
package keys

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/you/advntp/internal/ntp"
)

var b64 = base64.StdEncoding

// Random returns n cryptographically random bytes.
func Random(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
	return b
}

// RandomKeyID returns a non-zero random 32-bit key ID (no sequential IDs,
// so they reveal nothing about how many devices exist).
func RandomKeyID() uint32 {
	for {
		v := binary.BigEndian.Uint32(Random(4))
		if v != 0 {
			return v
		}
	}
}

// NewMaster returns a fresh 256-bit master key.
func NewMaster() []byte { return Random(32) }

// DeriveClientKey derives a device's key from a master key. The generation
// number gives the same device a fresh, unrelated key on every re-key.
func DeriveClientKey(master []byte, clientID string, gen int, kt ntp.KeyType) ([]byte, error) {
	if len(master) < 32 {
		return nil, errors.New("master key too short")
	}
	info := "advntp/client-key/v1|" + clientID + "|" + strconv.Itoa(gen) + "|" + string(kt)
	return hkdf.Key(sha256.New, master, []byte("advntp master"), info, kt.KeyLen())
}

// ---------- signed check-ins ----------

func apiKey(ntpKey []byte) []byte {
	k, _ := hkdf.Key(sha256.New, ntpKey, []byte("advntp api"), "advntp/api/v1", 32)
	return k
}

// Sign returns hex HMAC-SHA256 over the parts, keyed by a sub-key of ntpKey.
func Sign(ntpKey []byte, parts ...string) string {
	m := hmac.New(sha256.New, apiKey(ntpKey))
	m.Write([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(m.Sum(nil))
}

// VerifySig checks a Sign() value in constant time.
func VerifySig(ntpKey []byte, sig string, parts ...string) bool {
	want, _ := hex.DecodeString(Sign(ntpKey, parts...))
	got, err := hex.DecodeString(sig)
	return err == nil && hmac.Equal(want, got)
}

// CheckinMaxSkew is how far a check-in timestamp may be from server time.
const CheckinMaxSkew = 5 * time.Minute

// ---------- sealed key delivery ----------

// Sealed is an encrypted key delivery.
type Sealed struct {
	EphPub string `json:"eph_pub,omitempty"` // server's one-time X25519 key (first delivery)
	Salt   string `json:"salt,omitempty"`    // re-key deliveries
	Nonce  string `json:"nonce"`
	Data   string `json:"data"`
}

// KeyPayload is what gets sealed: the device's whole credential.
type KeyPayload struct {
	KeyID   uint32      `json:"key_id"`
	KeyType ntp.KeyType `json:"key_type"`
	Key     []byte      `json:"key"`
	Issued  time.Time   `json:"issued"`
	NTPPort int         `json:"ntp_port"`
}

// NewEphemeral creates the one-time X25519 key pair a device uses to receive
// its first key. The private key is kept only until the key arrives.
func NewEphemeral() (priv []byte, pub string, err error) {
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, "", err
	}
	return k.Bytes(), b64.EncodeToString(k.PublicKey().Bytes()), nil
}

// ValidPublic reports whether s is a usable X25519 public key.
func ValidPublic(s string) bool {
	b, err := b64.DecodeString(s)
	if err != nil {
		return false
	}
	_, err = ecdh.X25519().NewPublicKey(b)
	return err == nil
}

func gcm(key []byte) (cipher.AEAD, error) {
	c, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(c)
}

func seal(kek []byte, aad string, plain []byte) (nonce, data string, err error) {
	a, err := gcm(kek)
	if err != nil {
		return "", "", err
	}
	n := Random(a.NonceSize())
	return b64.EncodeToString(n), b64.EncodeToString(a.Seal(nil, n, plain, []byte(aad))), nil
}

func open(kek []byte, aad string, s Sealed) ([]byte, error) {
	a, err := gcm(kek)
	if err != nil {
		return nil, err
	}
	n, err1 := b64.DecodeString(s.Nonce)
	d, err2 := b64.DecodeString(s.Data)
	if err1 != nil || err2 != nil || len(n) != a.NonceSize() {
		return nil, errors.New("malformed sealed key")
	}
	p, err := a.Open(nil, n, d, []byte(aad))
	if err != nil {
		return nil, errors.New("sealed key failed to decrypt (wrong key or tampered)")
	}
	return p, nil
}

// SealToDevice encrypts plain so only the holder of the X25519 private key
// matching devicePub can read it.
func SealToDevice(devicePub, clientID string, plain []byte) (Sealed, error) {
	pb, err := b64.DecodeString(devicePub)
	if err != nil {
		return Sealed{}, err
	}
	peer, err := ecdh.X25519().NewPublicKey(pb)
	if err != nil {
		return Sealed{}, err
	}
	eph, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return Sealed{}, err
	}
	shared, err := eph.ECDH(peer)
	if err != nil {
		return Sealed{}, err
	}
	salt := append(append([]byte{}, pb...), eph.PublicKey().Bytes()...)
	kek, err := hkdf.Key(sha256.New, shared, salt, "advntp/key-delivery/v1|"+clientID, 32)
	if err != nil {
		return Sealed{}, err
	}
	n, d, err := seal(kek, clientID, plain)
	return Sealed{EphPub: b64.EncodeToString(eph.PublicKey().Bytes()), Nonce: n, Data: d}, err
}

// OpenOnDevice decrypts a SealToDevice result with the device's private key.
func OpenOnDevice(priv []byte, clientID string, s Sealed) ([]byte, error) {
	k, err := ecdh.X25519().NewPrivateKey(priv)
	if err != nil {
		return nil, err
	}
	sb, err := b64.DecodeString(s.EphPub)
	if err != nil {
		return nil, err
	}
	srv, err := ecdh.X25519().NewPublicKey(sb)
	if err != nil {
		return nil, err
	}
	shared, err := k.ECDH(srv)
	if err != nil {
		return nil, err
	}
	salt := append(append([]byte{}, k.PublicKey().Bytes()...), sb...)
	kek, err := hkdf.Key(sha256.New, shared, salt, "advntp/key-delivery/v1|"+clientID, 32)
	if err != nil {
		return nil, err
	}
	return open(kek, clientID, s)
}

// SealWithKey encrypts a replacement key under the device's current key.
func SealWithKey(current []byte, clientID string, plain []byte) (Sealed, error) {
	salt := Random(16)
	kek, err := hkdf.Key(sha256.New, current, salt, "advntp/rekey/v1|"+clientID, 32)
	if err != nil {
		return Sealed{}, err
	}
	n, d, err := seal(kek, clientID, plain)
	return Sealed{Salt: b64.EncodeToString(salt), Nonce: n, Data: d}, err
}

// OpenWithKey decrypts a SealWithKey result.
func OpenWithKey(current []byte, clientID string, s Sealed) ([]byte, error) {
	salt, err := b64.DecodeString(s.Salt)
	if err != nil || len(salt) != 16 {
		return nil, errors.New("malformed re-key")
	}
	kek, err := hkdf.Key(sha256.New, current, salt, "advntp/rekey/v1|"+clientID, 32)
	if err != nil {
		return nil, err
	}
	return open(kek, clientID, s)
}
