//go:build relay

package main

import (
	"net"
	"testing"
	"time"

	"github.com/you/advntp/internal/ntp"
)

func TestRelayReply(t *testing.T) {
	req := (&ntp.Packet{Version: 4, Mode: ntp.ModeClient, XmitTime: 12345}).Marshal()
	src := relaySource{synced: true, stratum: 3, refID: 0x0a0a00c8, refTime: time.Now(), delay: time.Millisecond, disp: time.Millisecond}
	out := relayReply(req, net.ParseIP("10.10.0.50"), time.Now(), src)
	p, _, err := ntp.Parse(out)
	if err != nil || p.Mode != ntp.ModeServer || p.Stratum != 3 || p.OrigTime != 12345 || p.Leap != ntp.LeapNone || p.RefID != 0x0a0a00c8 {
		t.Fatalf("bad reply %+v %v", p, err)
	}
	if d := time.Until(ntp.FromNTP(p.XmitTime)); d > time.Second || d < -time.Second {
		t.Fatal("transmit time off", d)
	}
	src.synced = false
	p, _, _ = ntp.Parse(relayReply(req, nil, time.Now(), src))
	if p.Leap != ntp.LeapUnsync || p.Stratum != 16 {
		t.Fatal("unsynced relay must say so", p)
	}
	ctl := (&ntp.Packet{Version: 2, Mode: 6}).Marshal() // control (ntpq) — never answered
	if relayReply(ctl, nil, time.Now(), src) != nil {
		t.Fatal("answered a control packet")
	}
}

func TestRelayNetsAndLimit(t *testing.T) {
	_, n, _ := net.ParseCIDR("10.10.0.0/24")
	relay.Lock()
	relay.nets, relay.served = []*net.IPNet{n}, []*net.IPNet{n}
	relay.Unlock()
	if !relayAllowed(net.ParseIP("10.10.0.77")) || relayAllowed(net.ParseIP("8.8.8.8")) || relayAllowed(net.ParseIP("10.10.1.5")) {
		t.Fatal("subnet filter wrong")
	}
	now := time.Now()
	ok := 0
	for i := 0; i < 20; i++ {
		if relayLimit("10.10.0.77", now) {
			ok++
		}
	}
	if ok != 8 {
		t.Fatal("burst should be 8, got", ok)
	}
}

func TestRelayChoice(t *testing.T) {
	relayChoiceFile = t.TempDir() + "/relay-networks"
	_, lan, _ := net.ParseCIDR("10.10.0.0/24")
	_, iot, _ := net.ParseCIDR("10.20.0.0/24")
	_, lo, _ := net.ParseCIDR("127.0.0.0/8")
	relay.Lock()
	relay.nets = []*net.IPNet{lo, lan, iot}
	relay.Unlock()
	relaySetChoice(nil) // default: all
	if !relayAllowed(net.ParseIP("10.10.0.9")) || !relayAllowed(net.ParseIP("10.20.0.9")) {
		t.Fatal("default should serve every local network")
	}
	relaySetChoice([]string{"10.20.0.0/24"}) // only the device VLAN
	if relayAllowed(net.ParseIP("10.10.0.9")) {
		t.Fatal("LAN still served after choosing only the device network")
	}
	if !relayAllowed(net.ParseIP("10.20.0.9")) || !relayAllowed(net.ParseIP("127.0.0.1")) {
		t.Fatal("chosen network / loopback not served")
	}
	r := relayReport()
	if len(r.Networks) != 2 || len(r.Served) != 1 || r.Served[0] != "10.20.0.0/24" {
		t.Fatalf("report %+v", r)
	}
	relaySetChoice([]string{"192.168.9.0/24"}) // chosen network not on this machine: serves nothing but itself
	if relayAllowed(net.ParseIP("10.20.0.9")) || relayAllowed(net.ParseIP("10.10.0.9")) {
		t.Fatal("served a network that wasn't chosen")
	}
	relaySetChoice(nil)
}
