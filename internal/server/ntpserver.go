// Package server is the NTP UDP responder. It only answers requests that are
// signed with a key belonging to an approved client.
package server

import (
	"log"
	"net"
	"sort"
	"sync"
	"time"

	"github.com/you/advntp/internal/ntp"
	"github.com/you/advntp/internal/store"
	"github.com/you/advntp/internal/timesource"
)

type Rejected struct {
	IP       string    `json:"ip"`
	Reason   string    `json:"reason"`
	KeyID    uint32    `json:"key_id,omitempty"`
	Count    uint64    `json:"count"`
	LastSeen time.Time `json:"last_seen"`
}

type Stats struct {
	Served   uint64 `json:"served"`
	Rejected uint64 `json:"rejected"`
	Limited  uint64 `json:"rate_limited"`
}

type NTPServer struct {
	st    *store.Store
	clock *timesource.Clock

	mu       sync.Mutex
	stats    Stats
	rejected map[string]*Rejected
	rate     map[string]*bucket
}

type bucket struct {
	tokens float64
	last   time.Time
}

func New(st *store.Store, clock *timesource.Clock) *NTPServer {
	return &NTPServer{st: st, clock: clock, rejected: map[string]*Rejected{}, rate: map[string]*bucket{}}
}

func (s *NTPServer) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stats
}

func (s *NTPServer) RejectedList() []Rejected {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Rejected, 0, len(s.rejected))
	for _, r := range s.rejected {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastSeen.After(out[j].LastSeen) })
	if len(out) > 100 {
		out = out[:100]
	}
	return out
}

func (s *NTPServer) ClearRejected() {
	s.mu.Lock()
	s.rejected = map[string]*Rejected{}
	s.mu.Unlock()
}

func (s *NTPServer) ListenAndServe(addr string) error {
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		return err
	}
	log.Printf("ntp: listening on udp %s", addr)
	go s.janitor()
	buf := make([]byte, 1024)
	for {
		n, raddr, err := pc.ReadFrom(buf)
		recv := time.Now()
		if err != nil {
			return err
		}
		if reply := s.handle(buf[:n], raddr, recv); reply != nil {
			_, _ = pc.WriteTo(reply, raddr)
		}
	}
}

// allow is a per-IP token bucket (burst 8, refill 2/s) against floods.
func (s *NTPServer) allow(ip string, now time.Time) bool {
	b, ok := s.rate[ip]
	if !ok {
		if len(s.rate) > 50000 {
			return false
		}
		b = &bucket{tokens: 8, last: now}
		s.rate[ip] = b
	}
	b.tokens += now.Sub(b.last).Seconds() * 2
	if b.tokens > 8 {
		b.tokens = 8
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

func (s *NTPServer) janitor() {
	for range time.Tick(time.Minute) {
		cut := time.Now().Add(-5 * time.Minute)
		s.mu.Lock()
		for ip, b := range s.rate {
			if b.last.Before(cut) {
				delete(s.rate, ip)
			}
		}
		if len(s.rejected) > 1000 {
			s.rejected = map[string]*Rejected{}
		}
		s.mu.Unlock()
	}
}

func (s *NTPServer) reject(ip, reason string, keyID uint32) {
	k := ip + "|" + reason
	r, ok := s.rejected[k]
	if !ok {
		r = &Rejected{IP: ip, Reason: reason, KeyID: keyID}
		s.rejected[k] = r
	}
	r.Count++
	r.LastSeen = time.Now()
	s.stats.Rejected++
}

func kod(req *ntp.Packet, code string) []byte {
	p := &ntp.Packet{Leap: ntp.LeapUnsync, Version: req.Version, Mode: ntp.ModeServer,
		Stratum: 0, RefID: ntp.RefIDString(code), OrigTime: req.XmitTime}
	return p.Marshal()
}

func (s *NTPServer) handle(b []byte, raddr net.Addr, recv time.Time) []byte {
	ip := raddr.String()
	if ua, ok := raddr.(*net.UDPAddr); ok {
		ip = ua.IP.String()
	}
	req, mac, err := ntp.Parse(b)
	if err != nil || req.Mode != ntp.ModeClient {
		return nil
	}

	s.mu.Lock()
	if !s.allow(ip, recv) {
		s.stats.Limited++
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()

	settings := s.st.Settings()
	deny := func(reason, code string, keyID uint32) []byte {
		s.mu.Lock()
		s.reject(ip, reason, keyID)
		s.mu.Unlock()
		if settings.DenyMode == "kod" {
			return kod(req, code)
		}
		return nil
	}

	if mac == nil {
		return deny("no key (unregistered client)", "DENY", 0)
	}
	key, clientID, ok := s.st.LookupKey(mac.KeyID)
	if !ok {
		return deny("unknown or unapproved key", "CRYP", mac.KeyID)
	}
	if !ntp.Verify(key.Type, key.Raw, b, mac) {
		return deny("bad signature", "CRYP", mac.KeyID)
	}

	snap := s.clock.Snapshot()
	ver := req.Version
	if ver < 1 || ver > 4 {
		ver = 4
	}
	poll := req.Poll
	if poll < 4 {
		poll = 4
	} else if poll > 17 {
		poll = 17
	}
	resp := &ntp.Packet{
		Leap: ntp.LeapNone, Version: ver, Mode: ntp.ModeServer, Stratum: snap.Stratum,
		Poll: poll, Precision: -20,
		RootDelay: ntp.ShortFromDuration(snap.RootDelay),
		RootDisp:  ntp.ShortFromDuration(10*time.Millisecond + time.Since(snap.RefTime.Add(-snap.Offset))/100000),
		RefID:     snap.RefID, RefTime: ntp.ToNTP(snap.RefTime),
		OrigTime: req.XmitTime, RecvTime: ntp.ToNTP(recv.Add(snap.Offset)),
	}
	if !snap.Synced {
		resp.Leap, resp.Stratum = ntp.LeapUnsync, 16
	}
	resp.XmitTime = ntp.ToNTP(time.Now().Add(snap.Offset))
	out := ntp.Sign(key.Type, key.Raw, key.ID, resp.Marshal())

	s.mu.Lock()
	s.stats.Served++
	s.mu.Unlock()
	s.st.Touch(clientID, ip)
	s.st.KeyUsed(clientID, key.ID) // using the newest key ends the old key's grace period
	return out
}
