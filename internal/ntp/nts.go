package ntp

import (
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"time"
)

// Network Time Security (RFC 8915): NTP whose answers are authenticated, so
// nobody on the path can feed this server a wrong time.
//
//  1. NTS-KE: a TLS 1.3 connection (port 4460, normal certificate checks)
//     agrees on AES-SIV-CMAC-256 and gives two keys (client→server and
//     server→client) plus a few cookies.
//  2. Each NTP request carries a cookie (the server keeps no state) and is
//     authenticated with the C2S key; the reply is authenticated with the S2C
//     key and brings fresh cookies, encrypted.

const (
	ntsKEPort   = "4460"
	ntsALPN     = "ntske/1"
	aeadSIV256  = 15
	ntsMaxCooks = 8

	// NTS-KE record types
	keEnd    = 0
	keProto  = 1
	keError  = 2
	keWarn   = 3
	keAEAD   = 4
	keCookie = 5
	keServer = 6
	kePort   = 7

	// NTP extension field types
	efUID         = 0x0104
	efCookie      = 0x0204
	efPlaceholder = 0x0304
	efAuth        = 0x0404
)

// NTSClient keeps one NTS association (keys + cookies) with a server.
type NTSClient struct {
	Host string // as configured, e.g. time.cloudflare.com (or host:4460)

	mu      sync.Mutex
	c2s     []byte
	s2c     []byte
	cookies [][]byte
	ntpAddr string // where to send NTP (the KE server may name another)
	fails   int

	rootCAs *x509.CertPool // tests only: trust this instead of the system roots
}

func NewNTSClient(host string) *NTSClient { return &NTSClient{Host: host} }

// NTPAddr is where the key exchange said to send time requests ("" before it).
func (n *NTSClient) NTPAddr() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.ntpAddr
}

func keRecord(typ uint16, critical bool, body []byte) []byte {
	if critical {
		typ |= 0x8000
	}
	b := make([]byte, 4, 4+len(body))
	binary.BigEndian.PutUint16(b, typ)
	binary.BigEndian.PutUint16(b[2:], uint16(len(body)))
	return append(b, body...)
}

func u16(v uint16) []byte { return []byte{byte(v >> 8), byte(v)} }

// keyExchange runs NTS-KE and replaces the keys and cookies.
func (n *NTSClient) keyExchange(timeout time.Duration) error {
	host, port, err := net.SplitHostPort(n.Host)
	if err != nil {
		host, port = n.Host, ntsKEPort
	}
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: timeout}, "tcp", net.JoinHostPort(host, port), &tls.Config{
		ServerName: host, MinVersion: tls.VersionTLS13, NextProtos: []string{ntsALPN}, RootCAs: n.rootCAs,
	})
	if err != nil {
		return fmt.Errorf("NTS key exchange: %w", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	cs := conn.ConnectionState()
	if cs.NegotiatedProtocol != ntsALPN {
		return errors.New("NTS key exchange: the server doesn't speak NTS")
	}
	req := append(keRecord(keProto, true, u16(0)), keRecord(keAEAD, true, u16(aeadSIV256))...)
	req = append(req, keRecord(keEnd, true, nil)...)
	if _, err := conn.Write(req); err != nil {
		return fmt.Errorf("NTS key exchange: %w", err)
	}

	var cookies [][]byte
	server, ntpPort := host, "123"
	protoOK, aeadOK := false, false
	hdr := make([]byte, 4)
	for {
		if _, err := io.ReadFull(conn, hdr); err != nil {
			return fmt.Errorf("NTS key exchange: %w", err)
		}
		typ := binary.BigEndian.Uint16(hdr) & 0x7fff
		body := make([]byte, binary.BigEndian.Uint16(hdr[2:]))
		if _, err := io.ReadFull(conn, body); err != nil {
			return fmt.Errorf("NTS key exchange: %w", err)
		}
		switch typ {
		case keEnd:
			goto done
		case keProto:
			for i := 0; i+1 < len(body); i += 2 {
				protoOK = protoOK || binary.BigEndian.Uint16(body[i:]) == 0
			}
		case keError:
			code := -1
			if len(body) >= 2 {
				code = int(binary.BigEndian.Uint16(body))
			}
			return fmt.Errorf("NTS key exchange: the server refused (error %d)", code)
		case keAEAD:
			aeadOK = len(body) >= 2 && binary.BigEndian.Uint16(body) == aeadSIV256
		case keCookie:
			if len(body) > 0 && len(cookies) < ntsMaxCooks {
				cookies = append(cookies, body)
			}
		case keServer:
			server = string(body)
		case kePort:
			if len(body) == 2 {
				ntpPort = strconv.Itoa(int(binary.BigEndian.Uint16(body)))
			}
		}
	}
done:
	if !protoOK || !aeadOK {
		return errors.New("NTS key exchange: no common protocol / algorithm")
	}
	if len(cookies) == 0 {
		return errors.New("NTS key exchange: the server sent no cookies")
	}
	ctx := []byte{0, 0, 0, aeadSIV256, 0}
	c2s, err := cs.ExportKeyingMaterial("EXPORTER-network-time-security", ctx, sivKeyLen)
	if err != nil {
		return err
	}
	ctx[4] = 1
	s2c, err := cs.ExportKeyingMaterial("EXPORTER-network-time-security", ctx, sivKeyLen)
	if err != nil {
		return err
	}
	n.c2s, n.s2c, n.cookies = c2s, s2c, cookies
	n.ntpAddr = net.JoinHostPort(server, ntpPort)
	n.fails = 0
	return nil
}

// extField builds an NTP extension field (RFC 7822), padded to 4 bytes.
func extField(typ uint16, body []byte) []byte {
	l := 4 + (len(body)+3)/4*4
	if l < 16 {
		l = 16
	}
	b := make([]byte, l)
	binary.BigEndian.PutUint16(b, typ)
	binary.BigEndian.PutUint16(b[2:], uint16(l))
	copy(b[4:], body)
	return b
}

func pad4(b []byte) []byte {
	return append(b, make([]byte, (4-len(b)%4)%4)...)
}

// Query does one NTS-authenticated NTP exchange (running the key exchange
// first when there are no keys or cookies left).
func (n *NTSClient) Query(timeout time.Duration) (*Result, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.c2s == nil || len(n.cookies) == 0 || n.fails >= 2 {
		if err := n.keyExchange(timeout + 2*time.Second); err != nil {
			return nil, err
		}
	}
	cookie := n.cookies[0]
	n.cookies = n.cookies[1:]

	var xmit [8]byte
	_, _ = rand.Read(xmit[:])
	xmitCookie := binary.BigEndian.Uint64(xmit[:])
	uid := make([]byte, 32)
	nonce := make([]byte, 16)
	_, _ = rand.Read(uid)
	_, _ = rand.Read(nonce)

	req := (&Packet{Version: 4, Mode: ModeClient, Poll: 6, XmitTime: xmitCookie}).Marshal()
	req = append(req, extField(efUID, uid)...)
	req = append(req, extField(efCookie, cookie)...)
	for i := len(n.cookies) + 1; i < ntsMaxCooks; i++ { // ask for cookies to refill the pool
		req = append(req, extField(efPlaceholder, make([]byte, len(cookie)))...)
	}
	tag, err := SIVSeal(n.c2s, [][]byte{req, nonce}, nil)
	if err != nil {
		return nil, err
	}
	auth := make([]byte, 4)
	binary.BigEndian.PutUint16(auth, uint16(len(nonce)))
	binary.BigEndian.PutUint16(auth[2:], uint16(len(tag)))
	auth = append(append(auth, pad4(nonce)...), pad4(tag)...)
	req = append(req, extField(efAuth, auth)...)

	conn, err := net.DialTimeout("udp", n.ntpAddr, timeout)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	t1 := time.Now()
	if _, err := conn.Write(req); err != nil {
		return nil, err
	}
	buf := make([]byte, 2048)
	var resp []byte
	var t4 time.Time
	for { // ignore stray packets that aren't the answer to this request
		m, err := conn.Read(buf)
		t4 = time.Now()
		if err != nil {
			n.fails++
			return nil, errors.New("no reply (this time server didn't answer within " + timeout.String() + ")")
		}
		if m >= HeaderLen && binary.BigEndian.Uint64(buf[24:]) == xmitCookie {
			resp = buf[:m]
			break
		}
	}
	p, _, err := Parse(resp)
	if err != nil {
		return nil, err
	}
	if p.Stratum == 0 && p.RefID == RefIDString("NTSN") {
		n.c2s, n.cookies = nil, nil // server lost our keys: new key exchange next time
		return nil, errors.New("the server asked for a new NTS key exchange")
	}
	if p.Mode != ModeServer {
		return nil, errors.New("unexpected mode in reply")
	}

	// walk the extension fields; everything before the authenticator is
	// authenticated, anything after it is ignored
	uidOK := false
	var plain []byte
	authed := false
	for off := HeaderLen; off+4 <= len(resp); {
		typ := binary.BigEndian.Uint16(resp[off:])
		l := int(binary.BigEndian.Uint16(resp[off+2:]))
		if l < 4 || l%4 != 0 || off+l > len(resp) {
			return nil, errors.New("malformed NTS reply")
		}
		body := resp[off+4 : off+l]
		switch typ {
		case efUID:
			uidOK = len(body) >= len(uid) && subtle.ConstantTimeCompare(body[:len(uid)], uid) == 1
		case efAuth:
			if len(body) < 4 {
				return nil, errors.New("malformed NTS authenticator")
			}
			nl, cl := int(binary.BigEndian.Uint16(body)), int(binary.BigEndian.Uint16(body[2:]))
			np := (nl + 3) / 4 * 4
			if 4+np+cl > len(body) {
				return nil, errors.New("malformed NTS authenticator")
			}
			pt, err := SIVOpen(n.s2c, [][]byte{resp[:off], body[4 : 4+nl]}, body[4+np:4+np+cl])
			if err != nil {
				n.fails++
				return nil, errors.New("reply failed NTS authentication")
			}
			plain, authed = pt, true
		}
		if authed {
			break
		}
		off += l
	}
	if !authed || !uidOK {
		n.fails++
		return nil, errors.New("reply is not NTS-authenticated")
	}
	// fresh cookies, encrypted inside the authenticator
	for off := 0; off+4 <= len(plain); {
		typ := binary.BigEndian.Uint16(plain[off:])
		l := int(binary.BigEndian.Uint16(plain[off+2:]))
		if l < 4 || off+l > len(plain) {
			break
		}
		if typ == efCookie && len(n.cookies) < ntsMaxCooks {
			n.cookies = append(n.cookies, append([]byte(nil), plain[off+4:off+l]...))
		}
		off += l
	}
	n.fails = 0
	if p.Stratum == 0 {
		var kod [4]byte
		binary.BigEndian.PutUint32(kod[:], p.RefID)
		return nil, fmt.Errorf("kiss-o'-death from server: %s", string(kod[:]))
	}
	off, delay := OffsetDelay(t1, FromNTP(p.RecvTime), FromNTP(p.XmitTime), t4)
	return &Result{
		Server: n.Host, Offset: off, Delay: delay, Stratum: p.Stratum, Leap: p.Leap, RefID: p.RefID,
		ServerTime: FromNTP(p.XmitTime), Authenticated: true,
		RootDelay: shortToDuration(p.RootDelay), RootDisp: shortToDuration(p.RootDisp),
	}, nil
}

// shortToDuration decodes NTP short format (16.16 seconds).
func shortToDuration(v uint32) time.Duration {
	return time.Duration(float64(v) / 65536 * float64(time.Second))
}
