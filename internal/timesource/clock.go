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
	"sort"
	"sync"
	"time"

	"github.com/you/advntp/internal/ntp"
	"github.com/you/advntp/internal/store"
)

type Upstream struct {
	Server  string  `json:"server"`
	OK      bool    `json:"ok"`
	Error   string  `json:"error,omitempty"`
	Offset  float64 `json:"offset_ms"`
	Delay   float64 `json:"delay_ms"`
	Stratum uint8   `json:"stratum"`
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
}

func New(st *store.Store) *Clock {
	return &Clock{st: st, kick: make(chan struct{}, 1), stratum: 16, gps: newGPSWatcher()}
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

func (c *Clock) syncInternet(s store.Settings, label string) {
	var results []*ntp.Result
	ups := make([]Upstream, 0, len(s.InternetServers))
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, srv := range s.InternetServers {
		wg.Add(1)
		go func(srv string) {
			defer wg.Done()
			r, err := ntp.Query(srv, nil, 3*time.Second)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				ups = append(ups, Upstream{Server: srv, Error: err.Error()})
				return
			}
			if r.Leap == ntp.LeapUnsync || r.Stratum >= 16 {
				ups = append(ups, Upstream{Server: srv, Error: "upstream unsynchronized"})
				return
			}
			r.Server = srv
			results = append(results, r)
			ups = append(ups, Upstream{Server: srv, OK: true, Offset: ms(r.Offset), Delay: ms(r.Delay), Stratum: r.Stratum})
		}(srv)
	}
	wg.Wait()
	sort.Slice(ups, func(i, j int) bool { return ups[i].Server < ups[j].Server })
	c.mu.Lock()
	c.upstreams = ups
	c.mu.Unlock()
	if len(results) == 0 {
		c.fail(label, "no internet time server answered")
		log.Printf("timesource: no upstream answered")
		return
	}
	// Median offset is robust against one bad/falseticking server.
	sort.Slice(results, func(i, j int) bool { return results[i].Offset < results[j].Offset })
	best := results[len(results)/2]
	st := best.Stratum + 1
	if st > 15 {
		st = 15
	}
	c.apply(best.Offset, st, refIDForHost(best.Server), best.Server, label, best.Delay)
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
