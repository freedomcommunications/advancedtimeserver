// Package ntp implements the NTPv4 wire format (RFC 5905) plus symmetric-key
// authentication: AES-CMAC (RFC 8573, recommended) and the legacy SHA1/MD5
// digests, in the key ID + MAC format used by chrony and ntpd.
package ntp

import (
	"crypto/md5"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"time"
)

const (
	HeaderLen = 48
	ntpEpoch  = 2208988800 // seconds between 1900-01-01 and 1970-01-01

	ModeClient = 3
	ModeServer = 4

	LeapNone   = 0
	LeapUnsync = 3
)

// KeyType is the MAC algorithm of a symmetric key (chrony's names).
type KeyType string

const (
	AES256 KeyType = "AES256" // AES-256-CMAC, 32-byte key — the default
	AES128 KeyType = "AES128" // AES-128-CMAC, 16-byte key (ntpsec "AES")
	SHA1   KeyType = "SHA1"   // legacy
	MD5    KeyType = "MD5"    // legacy, weak
)

// Valid reports whether k is a known key type.
func (k KeyType) Valid() bool { return k == AES256 || k == AES128 || k == SHA1 || k == MD5 }

// KeyLen is the key size we generate for this type.
func (k KeyType) KeyLen() int {
	switch k {
	case AES128:
		return 16
	case SHA1:
		return 20
	case MD5:
		return 16
	}
	return 32
}

func (k KeyType) DigestLen() int {
	switch k {
	case MD5, AES128, AES256:
		return 16
	}
	return sha1.Size
}

// Legacy reports whether the type is an old hash-based MAC.
func (k KeyType) Legacy() bool { return k == SHA1 || k == MD5 }

// Packet is an NTP header.
type Packet struct {
	Leap      uint8
	Version   uint8
	Mode      uint8
	Stratum   uint8
	Poll      int8
	Precision int8
	RootDelay uint32
	RootDisp  uint32
	RefID     uint32
	RefTime   uint64
	OrigTime  uint64
	RecvTime  uint64
	XmitTime  uint64
}

// MAC is the trailing authenticator on a packet.
type MAC struct {
	KeyID  uint32
	Digest []byte
}

func (p *Packet) Marshal() []byte {
	b := make([]byte, HeaderLen)
	b[0] = p.Leap<<6 | (p.Version&7)<<3 | p.Mode&7
	b[1] = p.Stratum
	b[2] = byte(p.Poll)
	b[3] = byte(p.Precision)
	binary.BigEndian.PutUint32(b[4:], p.RootDelay)
	binary.BigEndian.PutUint32(b[8:], p.RootDisp)
	binary.BigEndian.PutUint32(b[12:], p.RefID)
	binary.BigEndian.PutUint64(b[16:], p.RefTime)
	binary.BigEndian.PutUint64(b[24:], p.OrigTime)
	binary.BigEndian.PutUint64(b[32:], p.RecvTime)
	binary.BigEndian.PutUint64(b[40:], p.XmitTime)
	return b
}

// Parse decodes a packet and, if present, its MAC.
// Packets with extension fields (e.g. NTS) are reported as unauthenticated.
func Parse(b []byte) (*Packet, *MAC, error) {
	if len(b) < HeaderLen {
		return nil, nil, errors.New("short packet")
	}
	p := &Packet{
		Leap:      b[0] >> 6,
		Version:   (b[0] >> 3) & 7,
		Mode:      b[0] & 7,
		Stratum:   b[1],
		Poll:      int8(b[2]),
		Precision: int8(b[3]),
		RootDelay: binary.BigEndian.Uint32(b[4:]),
		RootDisp:  binary.BigEndian.Uint32(b[8:]),
		RefID:     binary.BigEndian.Uint32(b[12:]),
		RefTime:   binary.BigEndian.Uint64(b[16:]),
		OrigTime:  binary.BigEndian.Uint64(b[24:]),
		RecvTime:  binary.BigEndian.Uint64(b[32:]),
		XmitTime:  binary.BigEndian.Uint64(b[40:]),
	}
	rest := b[HeaderLen:]
	switch len(rest) {
	case 4 + sha1.Size, 4 + md5.Size:
		m := &MAC{KeyID: binary.BigEndian.Uint32(rest), Digest: append([]byte(nil), rest[4:]...)}
		return p, m, nil
	}
	return p, nil, nil
}

// Digest computes the MAC of data: AES-CMAC for AES keys, otherwise the
// classic H(key || data).
func Digest(t KeyType, key, data []byte) []byte {
	switch t {
	case AES128, AES256:
		m, err := CMAC(key, data)
		if err != nil {
			return make([]byte, 16) // wrong key size: never matches a real MAC
		}
		return m
	case MD5:
		s := md5.Sum(append(append([]byte{}, key...), data...))
		return s[:]
	}
	s := sha1.Sum(append(append([]byte{}, key...), data...))
	return s[:]
}

// Verify checks that raw (header || keyid || digest) is signed by key.
func Verify(t KeyType, key, raw []byte, m *MAC) bool {
	if m == nil || len(m.Digest) != t.DigestLen() {
		return false
	}
	want := Digest(t, key, raw[:HeaderLen])
	return subtle.ConstantTimeCompare(want, m.Digest) == 1
}

// Sign appends keyid+digest to a marshalled header.
func Sign(t KeyType, key []byte, keyID uint32, hdr []byte) []byte {
	out := append([]byte{}, hdr...)
	var id [4]byte
	binary.BigEndian.PutUint32(id[:], keyID)
	out = append(out, id[:]...)
	return append(out, Digest(t, key, hdr)...)
}

// ToNTP converts a time to a 64-bit NTP timestamp.
func ToNTP(t time.Time) uint64 {
	if t.IsZero() {
		return 0
	}
	sec := uint64(t.Unix() + ntpEpoch)
	frac := (uint64(t.Nanosecond()) << 32) / 1e9
	return sec<<32 | frac
}

// FromNTP converts a 64-bit NTP timestamp to time.
func FromNTP(v uint64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	sec := int64(v>>32) - ntpEpoch
	nsec := (int64(v&0xffffffff) * 1e9) >> 32
	return time.Unix(sec, nsec)
}

// ShortFromDuration encodes a duration as NTP short format (16.16 seconds).
func ShortFromDuration(d time.Duration) uint32 {
	if d < 0 {
		d = -d
	}
	return uint32(d.Seconds() * 65536)
}

// RefIDString packs up to 4 ASCII chars (e.g. "GPS", "LOCL").
func RefIDString(s string) uint32 {
	var b [4]byte
	copy(b[:], s)
	return binary.BigEndian.Uint32(b[:])
}

// Offset and delay from the four timestamps (RFC 5905 §8).
func OffsetDelay(t1, t2, t3, t4 time.Time) (offset, delay time.Duration) {
	offset = (t2.Sub(t1) + t3.Sub(t4)) / 2
	delay = t4.Sub(t1) - t3.Sub(t2)
	return
}
