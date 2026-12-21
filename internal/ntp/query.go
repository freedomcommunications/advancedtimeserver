package ntp

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"time"
)

// Key is a symmetric key used to authenticate requests.
type Key struct {
	ID   uint32
	Type KeyType
	Raw  []byte
}

// Result of a single NTP exchange.
type Result struct {
	Server        string
	Offset        time.Duration // add to local clock to get server time
	Delay         time.Duration
	Stratum       uint8
	Leap          uint8
	RefID         uint32
	ServerTime    time.Time
	Authenticated bool
	RootDelay     time.Duration // the server's own distance to its reference
	RootDisp      time.Duration
}

// RefIDText renders the reference ID as ASCII or dotted IP.
func (r Result) RefIDText() string {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], r.RefID)
	letters := true
	for _, c := range b {
		if !(c == 0 || c == ' ' || (c >= 'A' && c <= 'Z')) {
			letters = false
		}
	}
	if r.Stratum <= 1 || (letters && b[0] != 0) {
		out := []byte{}
		for _, c := range b {
			if c >= 32 && c < 127 {
				out = append(out, c)
			}
		}
		return string(out)
	}
	return net.IP(b[:]).String()
}

// Query performs one client/server exchange. If key is non-nil the request is
// signed and the reply must carry a valid MAC from the same key.
func Query(addr string, key *Key, timeout time.Duration) (*Result, error) {
	if _, _, err := net.SplitHostPort(addr); err != nil {
		addr = net.JoinHostPort(addr, "123")
	}
	conn, err := net.DialTimeout("udp", addr, timeout)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))

	// Random transmit timestamp (as chrony does) so replies can't be spoofed
	// by someone who only guesses our clock; we keep the real T1 locally.
	var nonce [8]byte
	_, _ = rand.Read(nonce[:])
	xmitCookie := binary.BigEndian.Uint64(nonce[:])

	req := &Packet{Version: 4, Mode: ModeClient, Poll: 6, XmitTime: xmitCookie}
	raw := req.Marshal()
	if key != nil {
		raw = Sign(key.Type, key.Raw, key.ID, raw)
	}
	t1 := time.Now()
	if _, err := conn.Write(raw); err != nil {
		return nil, err
	}
	buf := make([]byte, 512)
	n, err := conn.Read(buf)
	t4 := time.Now()
	if err != nil {
		if key != nil { // our own server: it stays silent for keys it doesn't accept
			return nil, fmt.Errorf("no reply (not approved yet, wrong key, or blocked): %w", err)
		}
		return nil, errors.New("no reply (this time server didn't answer within " + timeout.String() + ")")
	}
	resp, mac, err := Parse(buf[:n])
	if err != nil {
		return nil, err
	}
	if resp.Mode != ModeServer {
		return nil, errors.New("unexpected mode in reply")
	}
	if resp.OrigTime != xmitCookie {
		return nil, errors.New("reply origin timestamp mismatch (possible spoof)")
	}
	authed := false
	if key != nil {
		if mac == nil || mac.KeyID != key.ID || !Verify(key.Type, key.Raw, buf[:n], mac) {
			return nil, errors.New("reply failed authentication")
		}
		authed = true
	}
	if resp.Stratum == 0 {
		var kod [4]byte
		binary.BigEndian.PutUint32(kod[:], resp.RefID)
		return nil, fmt.Errorf("kiss-o'-death from server: %s", string(kod[:]))
	}
	t2 := FromNTP(resp.RecvTime)
	t3 := FromNTP(resp.XmitTime)
	off, delay := OffsetDelay(t1, t2, t3, t4)
	return &Result{
		Server: addr, Offset: off, Delay: delay, Stratum: resp.Stratum,
		Leap: resp.Leap, RefID: resp.RefID, ServerTime: t4.Add(off), Authenticated: authed,
		RootDelay: shortToDuration(resp.RootDelay), RootDisp: shortToDuration(resp.RootDisp),
	}, nil
}
