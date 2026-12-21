package ntp

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"io"
	"math/big"
	"net"
	"sync"
	"testing"
	"time"
)

// fakeNTS is a minimal NTS server (key exchange + NTP) for testing the client.
type fakeNTS struct {
	mu      sync.Mutex
	keys    map[string][2][]byte // cookie → c2s, s2c
	queries int
	ke      int
	udp     *net.UDPConn
	tlsLn   net.Listener
	pool    *x509.CertPool
}

func newFakeNTS(t *testing.T) *fakeNTS {
	f := &fakeNTS{keys: map[string][2][]byte{}}
	pk, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"},
		DNSNames: []string{"localhost"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &pk.PublicKey, pk)
	crt, _ := x509.ParseCertificate(der)
	f.pool = x509.NewCertPool()
	f.pool.AddCert(crt)
	var err error
	f.udp, err = net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	f.tlsLn, err = tls.Listen("tcp", "127.0.0.1:0", &tls.Config{MinVersion: tls.VersionTLS13, NextProtos: []string{ntsALPN},
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: pk}}})
	if err != nil {
		t.Fatal(err)
	}
	go f.serveKE()
	go f.serveNTP()
	t.Cleanup(func() { f.udp.Close(); f.tlsLn.Close() })
	return f
}

func (f *fakeNTS) newCookie(k [2][]byte) []byte {
	c := make([]byte, 100)
	_, _ = rand.Read(c)
	f.keys[string(c)] = k
	return c
}

func (f *fakeNTS) serveKE() {
	for {
		c, err := f.tlsLn.Accept()
		if err != nil {
			return
		}
		tc := c.(*tls.Conn)
		if tc.Handshake() != nil {
			c.Close()
			continue
		}
		hdr := make([]byte, 4)
		for { // read the client's records up to End of Message
			if _, err := io.ReadFull(tc, hdr); err != nil {
				break
			}
			body := make([]byte, binary.BigEndian.Uint16(hdr[2:]))
			io.ReadFull(tc, body)
			if binary.BigEndian.Uint16(hdr)&0x7fff == keEnd {
				break
			}
		}
		cs := tc.ConnectionState()
		ctx := []byte{0, 0, 0, aeadSIV256, 0}
		c2s, _ := cs.ExportKeyingMaterial("EXPORTER-network-time-security", ctx, 32)
		ctx[4] = 1
		s2c, _ := cs.ExportKeyingMaterial("EXPORTER-network-time-security", ctx, 32)
		f.mu.Lock()
		f.ke++
		out := append(keRecord(keProto, true, u16(0)), keRecord(keAEAD, true, u16(aeadSIV256))...)
		for i := 0; i < 8; i++ {
			out = append(out, keRecord(keCookie, false, f.newCookie([2][]byte{c2s, s2c}))...)
		}
		f.mu.Unlock()
		out = append(out, keRecord(keServer, true, []byte("127.0.0.1"))...)
		out = append(out, keRecord(kePort, true, u16(uint16(f.udp.LocalAddr().(*net.UDPAddr).Port)))...)
		out = append(out, keRecord(keEnd, true, nil)...)
		tc.Write(out)
		tc.Close()
	}
}

func (f *fakeNTS) serveNTP() {
	buf := make([]byte, 2048)
	for {
		n, from, err := f.udp.ReadFromUDP(buf)
		if err != nil {
			return
		}
		req := buf[:n]
		var uid, cookie []byte
		placeholders := 0
		var k [2][]byte
		ok := false
		for off := HeaderLen; off+4 <= len(req); {
			typ, l := binary.BigEndian.Uint16(req[off:]), int(binary.BigEndian.Uint16(req[off+2:]))
			body := req[off+4 : off+l]
			switch typ {
			case efUID:
				uid = body
			case efCookie:
				cookie = body
			case efPlaceholder:
				placeholders++
			case efAuth:
				f.mu.Lock()
				k, ok = f.keys[string(cookie)]
				f.mu.Unlock()
				nl, cl := int(binary.BigEndian.Uint16(body)), int(binary.BigEndian.Uint16(body[2:]))
				np := (nl + 3) / 4 * 4
				if _, err := SIVOpen(k[0], [][]byte{req[:off], body[4 : 4+nl]}, body[4+np:4+np+cl]); err != nil {
					ok = false
				}
			}
			off += l
		}
		if !ok {
			continue // bad cookie or authenticator: no answer
		}
		now := ToNTP(time.Now())
		resp := (&Packet{Version: 4, Mode: ModeServer, Stratum: 2, OrigTime: binary.BigEndian.Uint64(req[40:]),
			RecvTime: now, XmitTime: now, RootDelay: ShortFromDuration(2 * time.Millisecond)}).Marshal()
		resp = append(resp, extField(efUID, uid)...)
		var plain []byte
		f.mu.Lock()
		f.queries++
		for i := 0; i <= placeholders; i++ {
			plain = append(plain, extField(efCookie, f.newCookie(k))...)
		}
		f.mu.Unlock()
		nonce := make([]byte, 16)
		_, _ = rand.Read(nonce)
		ct, _ := SIVSeal(k[1], [][]byte{resp, nonce}, plain)
		auth := make([]byte, 4)
		binary.BigEndian.PutUint16(auth, 16)
		binary.BigEndian.PutUint16(auth[2:], uint16(len(ct)))
		auth = append(append(auth, nonce...), pad4(ct)...)
		resp = append(resp, extField(efAuth, auth)...)
		f.udp.WriteToUDP(resp, from)
	}
}

func TestNTSAgainstFakeServer(t *testing.T) {
	f := newFakeNTS(t)
	c := NewNTSClient("localhost:" + itoa(f.tlsLn.Addr().(*net.TCPAddr).Port))
	c.rootCAs = f.pool
	for i := 0; i < 20; i++ { // more queries than the first batch of cookies
		r, err := c.Query(2 * time.Second)
		if err != nil {
			t.Fatalf("query %d: %v", i, err)
		}
		if !r.Authenticated || r.Stratum != 2 || r.Offset > 50*time.Millisecond || r.Offset < -50*time.Millisecond {
			t.Fatalf("query %d: bad result %+v", i, r)
		}
		if r.RootDelay < time.Millisecond {
			t.Fatalf("root delay not decoded: %v", r.RootDelay)
		}
	}
	if f.ke != 1 {
		t.Fatalf("cookies should refill: %d key exchanges for 20 queries", f.ke)
	}
	if len(c.cookies) != ntsMaxCooks {
		t.Fatalf("cookie pool %d, want %d", len(c.cookies), ntsMaxCooks)
	}
	// a reply signed with the wrong key is refused
	c.s2c = make([]byte, 32)
	if _, err := c.Query(2 * time.Second); err == nil {
		t.Fatal("reply with a wrong key accepted")
	}
}

func itoa(v int) string { return big.NewInt(int64(v)).String() }
