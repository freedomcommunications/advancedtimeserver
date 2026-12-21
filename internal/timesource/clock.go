// Package timesource keeps the server's notion of "true time" by measuring the
// offset between the local system clock and a reference (internet NTP, GPS via
// gpsd, or the local clock). The NTP server and web page serve
// time.Now()+offset, so this works without root changing the system clock.
package timesource

import (
	"context"
	"encoding/binary"
	"hash/fnv"
	"log"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/you/advntp/internal/ntp"
	"github.com/you/advntp/internal/store"
)

type Upstream struct {
	Server  string  `json:"server"`
	NTS     bool    `json:"nts"` // authenticated with Network Time Security
	OK      bool    `json:"ok"`
	Error   string  `json:"error,omitempty"`
	Offset  float64 `json:"offset_ms"`
	Delay   float64 `json:"delay_ms"`
	Stratum uint8   `json:"stratum"`
	State   string  `json:"state,omitempty"` // used | rejected | standby (when OK)
	Note    string  `json:"note,omitempty"`
}

type Status struct {
	Configured string     `json:"configured"` // what the admin chose
	Active     string     `json:"active"`     // what is actually used now
	Synced     bool       `json:"synced"`
	Stratum    uint8      `json:"stratum"`
	RefID      string     `json:"refid"`
	OffsetMs   float64    `json:"offset_ms"`
	LastSync   time.Time  `json:"last_sync"`
	LastError  string     `json:"last_error,omitempty"`
	Upstreams  []Upstream `json:"upstreams,omitempty"`
	GPS        GPSStatus  `json:"gps"`
}

type Clock struct {
	st   *store.Store
	kick chan struct{}

	mu        sync.RWMutex
	offset    time.Duration
	stratum   uint8
	refID     uint32
	refName   string
	refTime   time.Time
	rootDelay time.Duration
	synced    bool
	active    string
	lastErr   string
	upstreams []Upstream

	gps       *gpsWatcher
	gpsCancel context.CancelFunc

	nts map[string]*ntp.NTSClient // NTS associations (keys, cookies) by host; Run goroutine only
}

func New(st *store.Store) *Clock {
	return &Clock{st: st, kick: make(chan struct{}, 1), stratum: 16, gps: newGPSWatcher(), nts: map[string]*ntp.NTSClient{}}
}

// Now returns the best estimate of true time.
func (c *Clock) Now() time.Time {
	c.mu.RLock()
	o := c.offset
	c.mu.RUnlock()
	return time.Now().Add(o)
}

// Snapshot is what the NTP server needs to build a reply header.
type Snapshot struct {
	Offset    time.Duration
	Stratum   uint8
	RefID     uint32
	RefTime   time.Time
	RootDelay time.Duration
	Synced    bool
}

func (c *Clock) Snapshot() Snapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return Snapshot{c.offset, c.stratum, c.refID, c.refTime, c.rootDelay, c.synced}
}

func (c *Clock) Status() Status {
	s := c.st.Settings()
	c.mu.RLock()
	defer c.mu.RUnlock()
	return Status{
		Configured: s.Source, Active: c.active, Synced: c.synced, Stratum: c.stratum,
		RefID: c.refName, OffsetMs: ms(c.offset), LastSync: c.refTime, LastError: c.lastErr,
		Upstreams: append([]Upstream(nil), c.upstreams...), GPS: c.gps.status(),
	}
}

// Kick forces an immediate re-sync (e.g. after settings change).
func (c *Clock) Kick() {
	select {
	case c.kick <- struct{}{}:
	default:
	}
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func (c *Clock) Run(ctx context.Context) {
	for {
		s := c.st.Settings()
		c.manageGPS(ctx, s)
		wait := time.Duration(s.PollSeconds) * time.Second
		if wait < 16*time.Second {
			wait = 16 * time.Second
		}
		switch s.Source {
		case "gps":
			// GPS samples arrive every second; re-evaluate frequently.
			if !c.syncGPS(s) && s.GPSFallback {
				c.syncInternet(s, "internet (GPS fallback)")
			}
			wait = 2 * time.Second
		case "local":
			c.syncLocal(s)
		default:
			c.syncInternet(s, "internet")
		}
		select {
		case <-ctx.Done():
			return
		case <-c.kick:
		case <-time.After(wait):
		}
	}
}

// manageGPS keeps the gpsd watcher running — always, so the GPS tab works
// before GPS is chosen as the time source; it only logs when it's the source.
func (c *Clock) manageGPS(ctx context.Context, s store.Settings) {
	c.gps.setQuiet(s.Source != "gps")
	want := s.GPSDAddr != ""
	if want && c.gpsCancel == nil {
		gctx, cancel := context.WithCancel(ctx)
		c.gpsCancel = cancel
		go c.gps.run(gctx, s.GPSDAddr)
	} else if (!want || c.gps.addr() != s.GPSDAddr) && c.gpsCancel != nil {
		c.gpsCancel()
		c.gpsCancel = nil
		if want {
			c.manageGPS(ctx, s)
		}
	}
}

// apply updates the offset: step on first sync / big jumps, otherwise
// low-pass filter so a single noisy sample can't yank served time.
func (c *Clock) apply(off time.Duration, stratum uint8, refID uint32, refName, active string, delay time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	diff := off - c.offset
	if !c.synced || c.active != active || diff > 128*time.Millisecond || diff < -128*time.Millisecond {
		c.offset = off
	} else {
		c.offset += diff / 4
	}
	c.stratum, c.refID, c.refName, c.active = stratum, refID, refName, active
	c.refTime = time.Now().Add(c.offset)
	c.rootDelay = delay
	c.synced = true
	c.lastErr = ""
}

func (c *Clock) fail(active, msg string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastErr = msg
	// Keep serving the last good offset for a while (holdover), then flag unsynced.
	if c.synced && time.Since(c.refTime.Add(-c.offset)) > 30*time.Minute {
		c.synced = false
		c.stratum = 16
	}
	if !c.synced {
		c.active = active
	}
}

func (c *Clock) syncLocal(s store.Settings) {
	st := s.LocalStratum
	if st < 1 || st > 15 {
		st = 10
	}
	c.mu.Lock()
	c.offset = 0
	c.mu.Unlock()
	c.apply(0, uint8(st), ntp.RefIDString("LOCL"), "LOCL", "local", 0)
}

// NTSPrefix marks a server that is used with Network Time Security,
// e.g. "nts:time.cloudflare.com" in the server list.
const NTSPrefix = "nts:"

// sampleServer asks one server a few times and keeps the answer with the
// shortest round trip (the least disturbed by network queues).
func (c *Clock) sampleServer(srv string, nts *ntp.NTSClient) (*ntp.Result, error) {
	var best *ntp.Result
	var lastErr error
	for i := 0; i < 3; i++ {
		var r *ntp.Result
		var err error
		if nts != nil {
			r, err = nts.Query(3 * time.Second)
		} else {
			r, err = ntp.Query(srv, nil, 3*time.Second)
		}
		if err != nil {
			lastErr = err
		} else if best == nil || r.Delay < best.Delay {
			best = r
		}
		if i < 2 {
			time.Sleep(2 * time.Second) // polite spacing: public servers limit bursts
		}
	}
	if best == nil {
		return nil, lastErr
	}
	return best, nil
}

func (c *Clock) syncInternet(s store.Settings, label string) {
	type answer struct {
		r   *ntp.Result
		nts bool
	}
	ups := make([]Upstream, len(s.InternetServers))
	ans := make([]answer, len(s.InternetServers))
	var wg sync.WaitGroup
	for i, entry := range s.InternetServers {
		srv, isNTS := strings.CutPrefix(strings.TrimSpace(entry), NTSPrefix)
		srv = strings.TrimSpace(srv)
		ups[i] = Upstream{Server: srv, NTS: isNTS}
		var nc *ntp.NTSClient
		if isNTS {
			if nc = c.nts[srv]; nc == nil {
				nc = ntp.NewNTSClient(srv)
				c.nts[srv] = nc
			}
		}
		wg.Add(1)
		go func(i int, srv string, nc *ntp.NTSClient) {
			defer wg.Done()
			r, err := c.sampleServer(srv, nc)
			switch {
			case err != nil:
				ups[i].Error = err.Error()
			case r.Leap == ntp.LeapUnsync || r.Stratum >= 16:
				ups[i].Error = "upstream unsynchronized"
			default:
				r.Server = srv
				ans[i] = answer{r, nc != nil}
				ups[i].OK, ups[i].Offset, ups[i].Delay, ups[i].Stratum = true, ms(r.Offset), ms(r.Delay), r.Stratum
			}
		}(i, srv, nc)
	}
	wg.Wait()

	// NTS answers can't have been tampered with, so when any NTS server
	// answers, only NTS servers decide the time; plain NTP is the fallback.
	haveNTS := false
	for _, a := range ans {
		haveNTS = haveNTS || (a.r != nil && a.nts)
	}
	var cs []candidate
	for i, a := range ans {
		if a.r == nil {
			continue
		}
		if haveNTS && !a.nts {
			ups[i].State, ups[i].Note = "standby", "plain NTP: only used when no NTS server answers"
			continue
		}
		// how far off this answer could be: half the round trip plus the
		// server's own distance to its reference, and a little for jitter
		lambda := a.r.Delay.Seconds()/2 + a.r.RootDelay.Seconds()/2 + a.r.RootDisp.Seconds() + 0.001
		cs = append(cs, candidate{idx: i, off: a.r.Offset.Seconds(), lambda: lambda})
	}
	keep := selectTrue(cs)
	kept := map[int]bool{}
	for _, k := range keep {
		kept[k] = true
	}
	for k, x := range cs {
		switch {
		case keep == nil:
			ups[x.idx].State, ups[x.idx].Note = "rejected", "no majority of servers agree"
		case kept[k]:
			ups[x.idx].State = "used"
		default:
			ups[x.idx].State, ups[x.idx].Note = "rejected", "disagrees with the other servers"
		}
	}
	c.mu.Lock()
	c.upstreams = ups
	c.mu.Unlock()

	switch {
	case len(cs) == 0:
		c.fail(label, "no internet time server answered")
		log.Printf("timesource: no upstream answered")
		return
	case keep == nil:
		c.fail(label, "the internet time servers disagree with each other — add more servers so a majority can agree")
		log.Printf("timesource: upstreams disagree, no majority — keeping the last good time")
		return
	}
	if len(keep) < len(cs) {
		var bad []string
		for k, x := range cs {
			if !kept[k] {
				bad = append(bad, ups[x.idx].Server)
			}
		}
		log.Printf("timesource: ignoring %s (disagrees with the other servers)", strings.Join(bad, ", "))
	}
	off, bi := combine(cs, keep)
	best := ans[cs[bi].idx].r
	st := best.Stratum + 1
	if st > 15 {
		st = 15
	}
	name := best.Server
	if ans[cs[bi].idx].nts {
		name += ", NTS-authenticated"
	}
	c.apply(time.Duration(off*float64(time.Second)), st, refIDForHost(best.Server), name, label, best.Delay+best.RootDelay)
}

func refIDForHost(h string) uint32 {
	host, _, err := net.SplitHostPort(h)
	if err != nil {
		host = h
	}
	if ips, err := net.LookupIP(host); err == nil {
		for _, ip := range ips {
			if v4 := ip.To4(); v4 != nil {
				return binary.BigEndian.Uint32(v4)
			}
		}
	}
	f := fnv.New32a()
	f.Write([]byte(host))
	return f.Sum32()
}

func (c *Clock) syncGPS(s store.Settings) bool {
	off, kind, ok := c.gps.offset()
	if !ok {
		c.fail("gps", "GPS: no usable fix from gpsd")
		return false
	}
	off += time.Duration(s.GPSOffsetMs * float64(time.Millisecond))
	c.apply(off, 1, ntp.RefIDString(kind), kind, "gps", 0)
	return true
}
