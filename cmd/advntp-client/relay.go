//go:build relay

package main

// Advanced Time Relay: the client built with -tags relay. It registers and
// keeps its own clock with its key like any client (the server must approve
// it), and also answers plain NTP on UDP port 123 — for printers, wall
// clocks, cameras and other devices that can't use keys — but only to
// devices on the relay's own local networks. It never answers while its own
// clock isn't synced (it says "unsynchronized", so devices ignore it).

import (
	"crypto/md5"
	"encoding/binary"
	"fmt"
	"log"
	"net"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/you/advntp/internal/ntp"
)

const (
	isRelay     = true
	productName = "Advanced Time Relay"
	progName    = "advntp-relay"
)

var relayAddr = ":123" // tests use another port

type relayBucket struct {
	tokens float64
	last   time.Time
}

var relay = struct {
	sync.Mutex
	stats  RelayStats
	nets   []*net.IPNet         // all local networks
	served []*net.IPNet         // the ones it answers (nets filtered by choice)
	choice []string             // chosen on the server; nil = all
	fwSet  string               // served IPv4 networks the firewall was last opened for
	seen   map[string]time.Time // device → last request
	rate   map[string]*relayBucket
}{seen: map[string]time.Time{}, rate: map[string]*relayBucket{}}

// relayReport goes into each check-in (shown on the server's Dashboard).
func relayReport() *RelayStats {
	relay.Lock()
	defer relay.Unlock()
	s := relay.stats
	cut := time.Now().Add(-24 * time.Hour)
	s.Devices = 0
	for ip, t := range relay.seen {
		if t.After(cut) {
			s.Devices++
		} else {
			delete(relay.seen, ip)
		}
	}
	s.Networks, s.Served = shownNets(relay.nets), shownNets(relay.served)
	return &s
}

func shownNets(nets []*net.IPNet) []string {
	var out []string
	for _, n := range nets {
		if !n.IP.IsLoopback() && !n.IP.IsLinkLocalUnicast() {
			out = append(out, n.String())
		}
	}
	sort.Strings(out)
	return out
}

// relayChoiceFile keeps the server's choice, so a restarted relay serves
// only the chosen networks from its first packet (before its first check-in).
var relayChoiceFile = "/etc/advntp/relay-networks"

// relaySetChoice takes the server's choice of networks to serve (nil = all).
func relaySetChoice(nets []string) {
	relay.Lock()
	changed := strings.Join(relay.choice, " ") != strings.Join(nets, " ")
	relay.choice = nets
	relay.served = filterNets(relay.nets, nets)
	relay.Unlock()
	if changed && isRoot() {
		_ = os.WriteFile(relayChoiceFile, []byte(strings.Join(nets, "\n")+"\n"), 0o644)
		log.Printf("relay: serving %s", map[bool]string{true: "all local networks", false: strings.Join(nets, ", ")}[len(nets) == 0])
	}
}

// filterNets keeps the local networks that were chosen; loopback is always
// kept (the relay asking itself), link-local only when everything is served.
func filterNets(local []*net.IPNet, choice []string) []*net.IPNet {
	if len(choice) == 0 {
		return local
	}
	want := map[string]bool{}
	for _, c := range choice {
		want[c] = true
	}
	var out []*net.IPNet
	for _, n := range local {
		if n.IP.IsLoopback() || want[n.String()] {
			out = append(out, n)
		}
	}
	return out
}

// localNets: the networks of this machine's interfaces (plus loopback).
func localNets() []*net.IPNet {
	var nets []*net.IPNet
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			nets = append(nets, &net.IPNet{IP: n.IP.Mask(n.Mask), Mask: n.Mask})
		}
	}
	return nets
}

func relayAllowed(ip net.IP) bool {
	relay.Lock()
	defer relay.Unlock()
	for _, n := range relay.served {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// relayLimit: per-device token bucket (burst 8, 2 per second) against floods.
func relayLimit(ip string, now time.Time) bool {
	relay.Lock()
	defer relay.Unlock()
	b := relay.rate[ip]
	if b == nil {
		if len(relay.rate) > 20000 {
			relay.rate = map[string]*relayBucket{}
		}
		b = &relayBucket{tokens: 8, last: now}
		relay.rate[ip] = b
	}
	b.tokens = min(8, b.tokens+now.Sub(b.last).Seconds()*2)
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// relaySource is what the relay knows about its own sync.
type relaySource struct {
	synced  bool
	stratum uint8
	refID   uint32
	refTime time.Time
	delay   time.Duration
	disp    time.Duration
}

func (a *Agent) relaySource() relaySource {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, at := a.last, a.lastAt
	if r == nil || a.cfg == nil {
		return relaySource{}
	}
	age := time.Since(at)
	off := r.Offset
	if off < 0 {
		off = -off
	}
	src := relaySource{
		// synced: heard from the server recently, it's synced, and our clock follows it
		synced:  age < 10*time.Minute && r.Leap != ntp.LeapUnsync && r.Stratum > 0 && r.Stratum < 15 && off < 500*time.Millisecond && a.disc != nil,
		stratum: r.Stratum + 1,
		refTime: at,
		delay:   r.Delay,
		disp:    time.Millisecond + off + time.Duration(float64(age)*15e-6),
	}
	if ip := net.ParseIP(a.cfg.NTPHost); ip != nil && ip.To4() != nil {
		src.refID = binary.BigEndian.Uint32(ip.To4())
	} else if ips, err := net.LookupIP(a.cfg.NTPHost); err == nil && len(ips) > 0 && ips[0].To4() != nil {
		src.refID = binary.BigEndian.Uint32(ips[0].To4())
	} else {
		h := md5.Sum([]byte(a.cfg.NTPHost))
		src.refID = binary.BigEndian.Uint32(h[:4])
	}
	return src
}

// relayReply answers one request, or returns nil to stay silent.
func relayReply(b []byte, ip net.IP, recv time.Time, src relaySource) []byte {
	req, _, err := ntp.Parse(b)
	if err != nil || req.Mode != ntp.ModeClient {
		return nil // only client requests: no control/private modes (amplification)
	}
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
		Leap: ntp.LeapNone, Version: ver, Mode: ntp.ModeServer, Stratum: src.stratum, Poll: poll, Precision: -20,
		RootDelay: ntp.ShortFromDuration(src.delay), RootDisp: ntp.ShortFromDuration(src.disp),
		RefID: src.refID, RefTime: ntp.ToNTP(src.refTime),
		OrigTime: req.XmitTime, RecvTime: ntp.ToNTP(recv),
	}
	if !src.synced {
		resp.Leap, resp.Stratum, resp.RefID = ntp.LeapUnsync, 16, ntp.RefIDString("INIT")
	}
	resp.XmitTime = ntp.ToNTP(time.Now())
	return resp.Marshal()
}

func startRelay(a *Agent) {
	if v := os.Getenv("ADVNTP_RELAY_ADDR"); v != "" { // tests only
		relayAddr = v
	}
	if b, err := os.ReadFile(relayChoiceFile); err == nil {
		relay.Lock()
		relay.choice = strings.Fields(string(b))
		relay.Unlock()
	}
	relay.Lock()
	relay.nets = localNets()
	relay.served = filterNets(relay.nets, relay.choice)
	relay.Unlock()
	go func() {
		for {
			n := localNets()
			synced := a.relaySource().synced
			relay.Lock()
			relay.nets = n
			relay.served = filterNets(n, relay.choice)
			relay.stats.Synced = synced
			served := shownNets(relay.served)
			relay.Unlock()
			syncRelayFirewall(served)
			time.Sleep(30 * time.Second) // networks can change (DHCP, new interface)
		}
	}()
	for {
		err := relayServe(a)
		relay.Lock()
		relay.stats.Serving = false
		if err != nil {
			relay.stats.Error = "can't serve time on port 123: " + err.Error()
		}
		relay.Unlock()
		log.Printf("relay: %v (retrying in 30s)", err)
		time.Sleep(30 * time.Second)
	}
}

func relayServe(a *Agent) error {
	pc, err := net.ListenPacket("udp", relayAddr)
	if err != nil {
		return err
	}
	defer pc.Close()
	relay.Lock()
	relay.stats.Serving, relay.stats.Error = true, ""
	relay.Unlock()
	log.Printf("relay: serving plain NTP on udp %s to local networks", relayAddr)
	var src relaySource
	var srcAt time.Time
	buf := make([]byte, 1024)
	for {
		n, raddr, err := pc.ReadFrom(buf)
		recv := time.Now()
		if err != nil {
			return err
		}
		ua, ok := raddr.(*net.UDPAddr)
		if !ok {
			continue
		}
		if !relayAllowed(ua.IP) {
			relay.Lock()
			relay.stats.Refused++
			relay.Unlock()
			continue
		}
		key := ua.IP.String()
		if !relayLimit(key, recv) {
			continue
		}
		if recv.Sub(srcAt) > time.Second {
			src, srcAt = a.relaySource(), recv
			relay.Lock()
			relay.stats.Synced = src.synced
			relay.Unlock()
		}
		if reply := relayReply(buf[:n], ua.IP, recv, src); reply != nil {
			if _, err := pc.WriteTo(reply, raddr); err == nil {
				relay.Lock()
				relay.stats.Requests++
				relay.seen[key] = recv
				relay.Unlock()
			}
		}
	}
}

// ---- firewall (ufw) ----

const relayUfwList = "/etc/advntp/relay-firewall"

// openRelayFirewall lets the local networks reach port 123 when ufw is on
// (at install; the running relay then keeps it to the served networks).
func openRelayFirewall() {
	if out, err := sh("ufw", "status"); err != nil || !strings.Contains(out, "Status: active") {
		return
	}
	_ = os.WriteFile(relayUfwList, nil, 0o644) // marks the firewall as ours to manage
	reconcileFirewall(shownNets(localNets()), true)
}

// syncRelayFirewall keeps the ufw rules equal to the served IPv4 networks,
// if the installer opened the firewall.
func syncRelayFirewall(served []string) {
	if _, err := os.Stat(relayUfwList); err != nil {
		return
	}
	key := strings.Join(served, ",")
	relay.Lock()
	same := relay.fwSet == key
	relay.fwSet = key
	relay.Unlock()
	if !same {
		reconcileFirewall(served, false)
	}
}

func reconcileFirewall(want []string, verbose bool) {
	b, _ := os.ReadFile(relayUfwList)
	have := map[string]bool{}
	for _, n := range strings.Fields(string(b)) {
		have[n] = true
	}
	keep := map[string]bool{}
	var now []string
	for _, n := range want {
		if ip, _, err := net.ParseCIDR(n); err != nil || ip.To4() == nil {
			continue // ufw rules here are IPv4 only
		}
		keep[n] = true
		now = append(now, n)
		if !have[n] {
			if _, err := sh("ufw", "allow", "from", n, "to", "any", "port", "123", "proto", "udp", "comment", "advntp-relay"); err == nil && verbose {
				fmt.Println("firewall: allowed NTP (123/udp) from", n)
			}
		}
	}
	for n := range have {
		if !keep[n] {
			_, _ = sh("ufw", "delete", "allow", "from", n, "to", "any", "port", "123", "proto", "udp")
			log.Printf("relay: firewall closed for %s (not served)", n)
		}
	}
	_ = os.WriteFile(relayUfwList, []byte(strings.Join(now, "\n")+"\n"), 0o644)
}

func closeRelayFirewall() {
	b, err := os.ReadFile(relayUfwList)
	if err != nil {
		return
	}
	for _, n := range strings.Fields(string(b)) {
		_, _ = sh("ufw", "delete", "allow", "from", n, "to", "any", "port", "123", "proto", "udp")
	}
	_ = os.Remove(relayUfwList)
}
