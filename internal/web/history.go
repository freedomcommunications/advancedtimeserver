package web

import (
	"encoding/json"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Offset history: the last 24 hours of each client's measured offset (one
// point per new measurement, from its check-ins) and of this server's own
// correction to its reference (one point a minute). Shown as small graphs on
// the Dashboard and a larger one when you click a client. Kept in memory and
// saved to <data>/history.json every few minutes, so a restart keeps it.

const (
	historyKeep  = 24 * time.Hour
	historyMax   = 2000 // points per series (a minute apart is 1440 a day)
	historyBins  = 96   // sparkline: 15-minute buckets
	serverSeries = "server"
)

type histPoint struct {
	T   int64   `json:"t"` // unix seconds (when measured)
	Off float32 `json:"o"` // ms: server − client (for the server: its correction)
	OK  bool    `json:"k"` // synced / alive at the time
}

type history struct {
	mu     sync.Mutex
	path   string
	series map[string][]histPoint
	dirty  bool
	frozen bool // a restore replaced history.json: don't overwrite it
}

func newHistory(dir string) *history {
	h := &history{path: filepath.Join(dir, "history.json"), series: map[string][]histPoint{}}
	if b, err := os.ReadFile(h.path); err == nil {
		_ = json.Unmarshal(b, &h.series)
	}
	h.trim(time.Now())
	go func() {
		for range time.Tick(3 * time.Minute) {
			h.save()
		}
	}()
	return h
}

// add records a point unless it repeats the last one's measurement time.
func (h *history) add(id string, at time.Time, offMs float64, ok bool) {
	if at.IsZero() || math.IsNaN(offMs) || math.IsInf(offMs, 0) {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.series[id]
	t := at.Unix()
	if n := len(s); n > 0 && s[n-1].T >= t {
		return
	}
	s = append(s, histPoint{T: t, Off: float32(offMs), OK: ok})
	if len(s) > historyMax {
		s = s[len(s)-historyMax:]
	}
	h.series[id] = s
	h.dirty = true
}

func (h *history) forget(id string) {
	h.mu.Lock()
	delete(h.series, id)
	h.dirty = true
	h.mu.Unlock()
}

func (h *history) trim(now time.Time) {
	cut := now.Add(-historyKeep).Unix()
	for id, s := range h.series {
		i := sort.Search(len(s), func(i int) bool { return s[i].T >= cut })
		if i == len(s) {
			delete(h.series, id)
		} else if i > 0 {
			h.series[id] = append([]histPoint(nil), s[i:]...)
		}
	}
}

func (h *history) freeze() {
	h.mu.Lock()
	h.frozen = true
	h.mu.Unlock()
}

func (h *history) save() {
	h.mu.Lock()
	h.trim(time.Now())
	if !h.dirty || h.frozen {
		h.mu.Unlock()
		return
	}
	b, err := json.Marshal(h.series)
	h.dirty = false
	h.mu.Unlock()
	if err != nil {
		return
	}
	tmp := h.path + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, h.path)
	}
}

func (h *history) points(id string, since time.Time) []histPoint {
	h.mu.Lock()
	defer h.mu.Unlock()
	cut := since.Unix()
	var out []histPoint
	for _, p := range h.series[id] {
		if p.T >= cut {
			out = append(out, p)
		}
	}
	return out
}

// sparks: per 15-minute bucket, the offset furthest from zero (null = no data).
func (h *history) sparks(now time.Time) map[string][]*float32 {
	h.mu.Lock()
	defer h.mu.Unlock()
	start := now.Add(-historyKeep).Unix()
	bin := int64(historyKeep/time.Second) / historyBins
	out := map[string][]*float32{}
	for id, s := range h.series {
		b := make([]*float32, historyBins)
		for _, p := range s {
			i := (p.T - start) / bin
			if i < 0 || i >= historyBins {
				continue
			}
			v := p.Off
			if b[i] == nil || abs32(v) > abs32(*b[i]) {
				b[i] = &v
			}
		}
		out[id] = b
	}
	return out
}

func abs32(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}

// GET /api/admin/history            → 24 h sparklines for every client + the server
// GET /api/admin/history?id=X&h=24  → every point for one series
func (w *Web) apiHistory(rw http.ResponseWriter, r *http.Request) {
	now := time.Now()
	id := r.URL.Query().Get("id")
	if id == "" {
		writeJSON(rw, 200, map[string]any{"bins": historyBins, "start": now.Add(-historyKeep).Unix(), "now": now.Unix(), "sparks": w.hist.sparks(now)})
		return
	}
	hours := 24
	if v := r.URL.Query().Get("h"); v == "1" || v == "6" {
		hours = map[string]int{"1": 1, "6": 6}[v]
	}
	pts := w.hist.points(id, now.Add(-time.Duration(hours)*time.Hour))
	if pts == nil {
		pts = []histPoint{}
	}
	writeJSON(rw, 200, map[string]any{"id": id, "hours": hours, "now": now.Unix(), "points": pts})
}
