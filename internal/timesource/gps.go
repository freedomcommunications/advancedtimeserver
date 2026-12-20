package timesource

import (
	"bufio"
	"context"
	"encoding/json"
	"log"
	"math"
	"net"
	"sort"
	"sync"
	"time"
)

// GPSStatus is shown on the admin page.
type GPSStatus struct {
	Connected  bool      `json:"connected"`
	Addr       string    `json:"addr"`
	Mode       int       `json:"mode"` // 0/1 = no fix, 2 = 2D, 3 = 3D
	Satellites int       `json:"satellites"`
	LastTime   time.Time `json:"last_time"`
	PPS        bool      `json:"pps"`
	Lat        float64   `json:"lat"`
	Lon        float64   `json:"lon"`
	Error      string    `json:"error,omitempty"`
	Devices    []GPSDev  `json:"devices,omitempty"` // receivers gpsd is reading

	// details for the GPS tab
	Sats           []GPSSat  `json:"sats,omitempty"`
	Visible        int       `json:"visible"`        // satellites seen
	HDOP           float64   `json:"hdop,omitempty"` // dilution of precision (lower = better geometry)
	PDOP           float64   `json:"pdop,omitempty"`
	VDOP           float64   `json:"vdop,omitempty"`
	Alt            float64   `json:"alt"`           // metres above sea level
	EPH            float64   `json:"eph,omitempty"` // estimated horizontal error, metres
	EPV            float64   `json:"epv,omitempty"`
	LastFixAt      time.Time `json:"last_fix_at"`
	FixSince       time.Time `json:"fix_since"`        // current fix held since
	PPSCount       int       `json:"pps_count"`        // pulses in the last minute
	PPSOffsetUs    float64   `json:"pps_offset_us"`    // mean PPS − system clock, last minute
	PPSJitterUs    float64   `json:"pps_jitter_us"`    // spread of those pulses
	SerialOffsetMs float64   `json:"serial_offset_ms"` // serial (NMEA) time − system clock
	SerialSamples  int       `json:"serial_samples"`   // in the last minute
	Watching       bool      `json:"watching"`         // the watcher is running
}

// GPSSat is one satellite from gpsd's SKY report.
type GPSSat struct {
	PRN  int     `json:"prn"`
	GNSS string  `json:"gnss"` // GPS, GLONASS, Galileo, BeiDou, QZSS, SBAS
	El   float64 `json:"el"`   // elevation, degrees
	Az   float64 `json:"az"`   // azimuth, degrees
	SNR  float64 `json:"snr"`  // signal strength, dB-Hz
	Used bool    `json:"used"`
}

var gnssNames = map[int]string{0: "GPS", 1: "SBAS", 2: "Galileo", 3: "BeiDou", 4: "IMES", 5: "QZSS", 6: "GLONASS", 7: "NavIC"}

// gnssOf names a satellite's system from gnssid, or guesses from the NMEA PRN.
func gnssOf(gnssid *int, prn int) string {
	if gnssid != nil {
		if n, ok := gnssNames[*gnssid]; ok {
			return n
		}
	}
	switch {
	case prn >= 1 && prn <= 32:
		return "GPS"
	case prn >= 33 && prn <= 64, prn >= 120 && prn <= 158:
		return "SBAS"
	case prn >= 65 && prn <= 96:
		return "GLONASS"
	case prn >= 201 && prn <= 263, prn >= 401 && prn <= 437:
		return "BeiDou"
	case prn >= 301 && prn <= 336:
		return "Galileo"
	case prn >= 193 && prn <= 202:
		return "QZSS"
	}
	return "?"
}

// GPSDev is a receiver gpsd reports (DEVICES / DEVICE messages).
type GPSDev struct {
	Path   string `json:"path"`
	Driver string `json:"driver,omitempty"`
	BPS    int    `json:"bps,omitempty"`
	Active bool   `json:"active"`
}

type sample struct {
	off  time.Duration
	at   time.Time
	kind string
}

// gpsWatcher talks to gpsd (https://gpsd.io) over its JSON socket.
// Best precision comes from PPS (pulse-per-second) messages; without PPS it
// falls back to TOFF (serial time vs. system clock) and finally TPV.
type gpsWatcher struct {
	mu      sync.Mutex
	st      GPSStatus
	samples []sample
	quiet   bool // GPS isn't the time source: watch for the GPS tab, don't log every retry
}

func (g *gpsWatcher) setQuiet(q bool) {
	g.mu.Lock()
	g.quiet = q
	g.mu.Unlock()
}

func newGPSWatcher() *gpsWatcher { return &gpsWatcher{} }

func (g *gpsWatcher) status() GPSStatus {
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.st
	st.Sats = append([]GPSSat(nil), g.st.Sats...)
	st.Devices = append([]GPSDev(nil), g.st.Devices...)
	// timing quality over the last minute
	cut := time.Now().Add(-time.Minute)
	var pps, ser []float64
	for _, s := range g.samples {
		if !s.at.After(cut) {
			continue
		}
		switch s.kind {
		case "PPS":
			pps = append(pps, float64(s.off)/float64(time.Microsecond))
		case "TOFF":
			ser = append(ser, float64(s.off)/float64(time.Millisecond))
		}
	}
	st.PPSCount, st.SerialSamples = len(pps), len(ser)
	if len(pps) > 0 {
		var sum, sq float64
		for _, v := range pps {
			sum += v
		}
		mean := sum / float64(len(pps))
		for _, v := range pps {
			sq += (v - mean) * (v - mean)
		}
		st.PPSOffsetUs, st.PPSJitterUs = mean, math.Sqrt(sq/float64(len(pps)))
	}
	if len(ser) > 0 {
		sort.Float64s(ser)
		st.SerialOffsetMs = ser[len(ser)/2]
	}
	return st
}

func (g *gpsWatcher) addr() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.st.Addr
}

// offset returns the median of recent samples, preferring PPS.
func (g *gpsWatcher) offset() (time.Duration, string, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.st.Mode < 2 {
		return 0, "", false
	}
	cut := time.Now().Add(-20 * time.Second)
	for _, kind := range []string{"PPS", "TOFF", "TPV"} {
		var offs []time.Duration
		for _, s := range g.samples {
			if s.kind == kind && s.at.After(cut) {
				offs = append(offs, s.off)
			}
		}
		if len(offs) >= 3 {
			sort.Slice(offs, func(i, j int) bool { return offs[i] < offs[j] })
			ref := "GPS"
			if kind == "PPS" {
				ref = "PPS"
			}
			return offs[len(offs)/2], ref, true
		}
	}
	return 0, "", false
}

func (g *gpsWatcher) add(kind string, off time.Duration) {
	g.samples = append(g.samples, sample{off, time.Now(), kind})
	if len(g.samples) > 64 {
		g.samples = g.samples[len(g.samples)-64:]
	}
}

func (g *gpsWatcher) run(ctx context.Context, addr string) {
	g.mu.Lock()
	g.st = GPSStatus{Addr: addr, Watching: true}
	g.samples = nil
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		g.st.Watching = false
		g.mu.Unlock()
	}()
	for ctx.Err() == nil {
		err := g.session(ctx, addr)
		g.mu.Lock()
		g.st.Connected = false
		g.st.Mode = 0
		if err != nil {
			g.st.Error = err.Error()
		}
		quiet := g.quiet
		g.mu.Unlock()
		wait := 5 * time.Second
		if quiet {
			wait = 20 * time.Second
		} else if err != nil && ctx.Err() == nil {
			log.Printf("gps: %v (retrying in 5s)", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
}

type gpsdMsg struct {
	Class      string  `json:"class"`
	Mode       int     `json:"mode"`
	Time       string  `json:"time"`
	Lat        float64 `json:"lat"`
	Lon        float64 `json:"lon"`
	USat       int     `json:"uSat"`
	NSat       int     `json:"nSat"`
	Satellites []struct {
		PRN    int     `json:"PRN"`
		El     float64 `json:"el"`
		Az     float64 `json:"az"`
		SS     float64 `json:"ss"`
		Used   bool    `json:"used"`
		GnssID *int    `json:"gnssid"`
	} `json:"satellites"`
	HDOP      float64  `json:"hdop"`
	PDOP      float64  `json:"pdop"`
	VDOP      float64  `json:"vdop"`
	Alt       float64  `json:"alt"`
	AltMSL    *float64 `json:"altMSL"`
	EPH       float64  `json:"eph"`
	EPX       float64  `json:"epx"`
	EPY       float64  `json:"epy"`
	EPV       float64  `json:"epv"`
	RealSec   int64    `json:"real_sec"`
	RealNsec  int64    `json:"real_nsec"`
	ClockSec  int64    `json:"clock_sec"`
	ClockNsec int64    `json:"clock_nsec"`
	Path      string   `json:"path"`
	Driver    string   `json:"driver"`
	BPS       int      `json:"bps"`
	Activated any      `json:"activated"`
	Devices   []struct {
		Path      string `json:"path"`
		Driver    string `json:"driver"`
		BPS       int    `json:"bps"`
		Activated any    `json:"activated"`
	} `json:"devices"`
}

// gpsdActive: gpsd sends "activated" as a timestamp (open) or 0/absent (closed).
func gpsdActive(v any) bool {
	switch x := v.(type) {
	case string:
		return x != ""
	case float64:
		return x != 0
	}
	return false
}

func (g *gpsWatcher) session(ctx context.Context, addr string) error {
	d := net.Dialer{Timeout: 5 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	go func() { <-ctx.Done(); conn.Close() }()
	if _, err := conn.Write([]byte(`?WATCH={"enable":true,"json":true,"pps":true};` + "\n")); err != nil {
		return err
	}
	g.mu.Lock()
	g.st.Connected, g.st.Error = true, ""
	g.mu.Unlock()

	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		recv := time.Now()
		_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
		var m gpsdMsg
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		g.mu.Lock()
		switch m.Class {
		case "DEVICES":
			g.st.Devices = nil
			for _, d := range m.Devices {
				g.st.Devices = append(g.st.Devices, GPSDev{d.Path, d.Driver, d.BPS, gpsdActive(d.Activated)})
			}
		case "DEVICE":
			if m.Path != "" {
				dev := GPSDev{m.Path, m.Driver, m.BPS, gpsdActive(m.Activated)}
				found := false
				for i := range g.st.Devices {
					if g.st.Devices[i].Path == m.Path {
						if dev.Driver == "" {
							dev.Driver = g.st.Devices[i].Driver
						}
						g.st.Devices[i], found = dev, true
					}
				}
				if !found {
					g.st.Devices = append(g.st.Devices, dev)
				}
			}
		case "TPV":
			if m.Mode >= 2 && g.st.Mode < 2 {
				g.st.FixSince = recv
			}
			g.st.Mode = m.Mode
			g.st.Lat, g.st.Lon = m.Lat, m.Lon
			if m.Mode >= 2 {
				g.st.LastFixAt = recv
				g.st.Alt = m.Alt
				if m.AltMSL != nil {
					g.st.Alt = *m.AltMSL
				}
				g.st.EPH, g.st.EPV = m.EPH, m.EPV
				if g.st.EPH == 0 && (m.EPX > 0 || m.EPY > 0) {
					g.st.EPH = math.Hypot(m.EPX, m.EPY)
				}
			}
			if t, err := time.Parse(time.RFC3339Nano, m.Time); err == nil && m.Mode >= 2 {
				g.st.LastTime = t
				// TPV is only used if no TOFF arrives; it carries serial latency.
				g.add("TPV", t.Sub(recv))
			}
		case "SKY":
			if m.HDOP > 0 {
				g.st.HDOP, g.st.PDOP, g.st.VDOP = m.HDOP, m.PDOP, m.VDOP
			}
			if len(m.Satellites) == 0 && m.USat == 0 && m.NSat == 0 {
				break // a SKY with only DOPs (some receivers): keep the last satellite list
			}
			n := m.USat
			sats := make([]GPSSat, 0, len(m.Satellites))
			for _, s := range m.Satellites {
				sats = append(sats, GPSSat{PRN: s.PRN, GNSS: gnssOf(s.GnssID, s.PRN), El: s.El, Az: s.Az, SNR: s.SS, Used: s.Used})
				if m.USat == 0 && s.Used {
					n++
				}
			}
			g.st.Satellites, g.st.Sats = n, sats
			g.st.Visible = len(sats)
			if m.NSat > g.st.Visible {
				g.st.Visible = m.NSat
			}
		case "TOFF":
			g.add("TOFF", time.Unix(m.RealSec, m.RealNsec).Sub(time.Unix(m.ClockSec, m.ClockNsec)))
		case "PPS":
			g.st.PPS = true
			g.add("PPS", time.Unix(m.RealSec, m.RealNsec).Sub(time.Unix(m.ClockSec, m.ClockNsec)))
		}
		g.mu.Unlock()
	}
	return sc.Err()
}
