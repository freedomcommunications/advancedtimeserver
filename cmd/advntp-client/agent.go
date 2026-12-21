package main

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/you/advntp/internal/ntp"
	"github.com/you/advntp/internal/store"
)

const systemAgentAddr = "127.0.0.1:47123"

// checkinEvery is how often the agent checks in with the server; a new key
// issued by the admin reaches the device within this time.
const checkinEvery = 60 * time.Second

// Agent runs in the background: waits for approval, checks in (collecting
// new keys), queries time and, when allowed, keeps the clock in sync. The
// desktop app controls it through a token-protected API on localhost.
type Agent struct {
	path   string
	system bool
	canSet bool

	mu          sync.Mutex
	cfg         *Config
	last        *ntp.Result
	lastAt      time.Time
	lastQuery   time.Time
	lastCheckin time.Time
	lastErr     string
	lastAdjust  string
	lastEvent   string // e.g. "received a new key"
	history     []histPoint
	disc        *discipline // clock discipline, while this agent sets the clock
	remoteBusy  bool        // carrying out a pushed update / reboot
	wake        chan struct{}

	rateChecked bool // the clock-rate direction was checked (once per start)

	adminFails int       // wrong computer-admin logins in a row (system agent)
	adminWait  time.Time // no more tries until then
}

type histPoint struct {
	T     int64   `json:"t"`
	Off   float64 `json:"off"`
	Delay float64 `json:"delay"`
}

func runAgent(path string, system bool, listen string) error {
	a := &Agent{path: path, system: system, wake: make(chan struct{}, 1)}
	a.canSet = system || isRoot()
	if system {
		secureSystemDir()   // (Windows) older versions left the folder open to all users
		settleUpdateState() // did a pushed update restart us / did the computer reboot?
		go osTimeGuard()    // keep Windows Time / timesyncd / chrony from coming back
		if isRelay {
			go startRelay(a) // Advanced Time Relay: plain NTP for local devices
		}
	}
	if c, err := loadCfg(path); err == nil {
		a.cfg = c
	} else if !errors.Is(err, errNotRegistered) {
		log.Printf("agent: %v", err)
	}

	var token string
	if system {
		if listen == "" {
			listen = systemAgentAddr
		}
		t, err := systemToken()
		if err != nil {
			return err
		}
		token = t
	} else {
		if listen == "" {
			listen = "127.0.0.1:0"
		}
		token = os.Getenv("ADVNTP_AGENT_TOKEN")
		if len(token) < 16 {
			return errors.New("ADVNTP_AGENT_TOKEN must be set (the desktop app does this)")
		}
		// Exit when the app that started us goes away (stdin closes).
		go func() { _, _ = io.Copy(io.Discard, os.Stdin); os.Exit(0) }()
	}

	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return fmt.Errorf("agent listen %s: %w", listen, err)
	}
	fmt.Printf("ADVNTP_AGENT_LISTEN %s\n", ln.Addr())
	log.Printf("agent %s: config %s, control API on %s, can set clock: %v", version, path, ln.Addr(), a.canSet)

	go a.loop()
	srv := &http.Server{Handler: a.handler(token), ReadHeaderTimeout: 5 * time.Second}
	return srv.Serve(ln)
}

// systemToken creates/reads the shared secret that lets local apps talk to
// the system agent. Readable by local users so the desktop app can use it.
func systemToken() (string, error) {
	p := filepath.Join(systemDir(), "agent.token")
	if b, err := os.ReadFile(p); err == nil && len(strings.TrimSpace(string(b))) >= 32 {
		return strings.TrimSpace(string(b)), nil
	}
	if err := os.MkdirAll(systemDir(), 0o755); err != nil {
		return "", err
	}
	t := store.RandHex(32)
	if err := os.WriteFile(p, []byte(t), 0o644); err != nil {
		return "", err
	}
	secureSystemDir() // (Windows) users may read this token, nothing else there
	return t, nil
}

func (a *Agent) kick() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

func (a *Agent) setClockAllowed() bool {
	if !a.canSet || a.cfg == nil {
		return false
	}
	if a.cfg.SetClock == nil {
		return a.system // the system agent sets the clock by default
	}
	return *a.cfg.SetClock
}

func (a *Agent) loop() {
	for {
		wait := a.tick()
		select {
		case <-a.wake:
		case <-time.After(wait):
		}
	}
}

func (a *Agent) save() {
	if err := saveCfg(a.path, a.cfg); err != nil {
		a.lastErr = "saving config: " + err.Error()
	}
}

// tick does one round of work and returns how long to wait.
func (a *Agent) tick() time.Duration {
	a.mu.Lock()
	if a.cfg == nil {
		a.mu.Unlock()
		return time.Hour
	}
	c := *a.cfg // work on a copy; network calls happen unlocked
	if a.cfg.Key != nil {
		k := *a.cfg.Key
		c.Key = &k
	}
	a.mu.Unlock()

	// 1. waiting for approval: poll pending / blocked / approved
	if c.Key == nil {
		if c.Status == "blocked" {
			return time.Hour
		}
		changed, err := pollStatus(&c)
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.cfg == nil || a.cfg.ID != c.ID {
			return time.Second
		}
		if err != nil {
			a.lastErr = "server: " + err.Error()
			return 10 * time.Second
		}
		a.lastErr = ""
		if changed {
			*a.cfg = c
			a.save()
			if c.Key != nil {
				a.lastEvent = "Registration successful — key received"
				return time.Second // query right away (also confirms the key to the server)
			}
		}
		return 5 * time.Second
	}

	// 2. check in: proves the key, picks up a new key if the admin issued one
	rekeyed := false
	if time.Since(a.lastCheckin) >= checkinEvery {
		a.mu.Lock()
		mode := "app"
		if a.system {
			mode = "system"
			if isRelay {
				mode = "relay"
			}
		}
		rep := newReport(mode, a.setClockAllowed(), a.last, a.lastAt, a.lastErr)
		rep.Relay = relayReport()
		a.mu.Unlock()
		if a.system {
			addUpdateReport(rep) // can take pushed updates; progress of the last one
			if rep.Error == "" {
				rep.Error = guardNote() // e.g. "Windows Time had been switched back on — turned it off again"
			}
			if rep.Error == "" && a.disc != nil && a.disc.atLimit() {
				rep.Error = fmt.Sprintf("this computer's clock drifts more than the client can correct (%.0f ppm) — it will saw-tooth between syncs", maxRate*1e6)
			}
		}
		what, err := checkin(&c, rep)
		if err == nil {
			applyClockPref(a.system) // 24-hour clock setting from the server
		}
		a.mu.Lock()
		if a.cfg == nil || a.cfg.ID != c.ID {
			a.mu.Unlock()
			return time.Second
		}
		a.lastCheckin = time.Now()
		switch {
		case err != nil:
			a.lastErr = err.Error()
		case strings.HasPrefix(what, "cmd:"):
			if a.system && remoteCapable() && !a.remoteBusy {
				a.remoteBusy = true
				go func(cmd string, c Config) {
					a.runRemoteCmd(cmd, c)
					a.mu.Lock()
					a.remoteBusy = false
					a.mu.Unlock()
				}(strings.TrimPrefix(what, "cmd:"), c)
			}
		case what == "blocked":
			*a.cfg = c
			a.save()
			a.last, a.lastErr, a.lastEvent = nil, "", "Registration blocked by the server admin — key deleted"
			a.mu.Unlock()
			return time.Hour
		case what == "rekeyed":
			*a.cfg = c
			a.save()
			rekeyed = true
			a.lastEvent = fmt.Sprintf("%s: received new key %d", time.Now().Format("15:04:05"), c.Key.ID)
			log.Printf("agent: received new key %d", c.Key.ID)
		}
		a.mu.Unlock()
	}

	// 3. query time (right away after a new key: that switches the server over)
	if !rekeyed && time.Since(a.lastQuery) < c.interval() {
		return minDur(c.interval()-time.Since(a.lastQuery), checkinEvery-time.Since(a.lastCheckin))
	}
	if a.system && !a.rateChecked {
		// before the first correction: which way does this computer's clock
		// speed control work? (Windows: checked once, then remembered)
		a.mu.Lock()
		allowed := a.setClockAllowed()
		a.mu.Unlock()
		if allowed {
			a.rateChecked = true
			msg := checkRateDirection(func() (time.Duration, error) {
				r, err := bestOf(&c, 4)
				if err != nil {
					return 0, err
				}
				return r.Offset, nil
			}, filepath.Dir(a.path))
			if msg != "" {
				log.Printf("agent: %s", msg)
				a.mu.Lock()
				a.lastEvent = time.Now().Format("15:04:05") + ": " + msg
				a.mu.Unlock()
			}
		}
	}
	r, err := bestOf(&c, 4)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.lastQuery = time.Now()
	if err != nil {
		a.lastErr = err.Error()
		return 15 * time.Second
	}
	a.last, a.lastAt = r, time.Now()
	if !strings.HasPrefix(a.lastErr, "check-in") && !strings.Contains(a.lastErr, "recognize") {
		a.lastErr = ""
	}
	a.history = append(a.history, histPoint{time.Now().UnixMilli(), ms(r.Offset), ms(r.Delay)})
	if len(a.history) > 240 {
		a.history = a.history[len(a.history)-240:]
	}
	if a.setClockAllowed() && r.Leap != ntp.LeapUnsync {
		if a.disc == nil {
			a.disc = newDiscipline(filepath.Join(filepath.Dir(a.path), "drift.txt"))
		}
		what, err := a.disc.update(r.Offset, r.Delay)
		switch {
		case err != nil:
			a.lastErr = "setting clock: " + err.Error()
		case what == "stepped":
			log.Printf("clock stepped by %+.3f ms", ms(r.Offset))
			a.history[len(a.history)-1].Off = 0
			r.Offset = 0 // the clock is now corrected
		}
		if a.disc.Status != "" {
			a.lastAdjust = time.Now().Format("15:04:05") + ": " + a.disc.Status
		}
	} else if a.disc != nil {
		// clock setting turned off: put the clock back to its normal speed
		// (the last speed-up/slow-down would otherwise stay in force) and
		// start fresh next time
		resetRate()
		a.disc = nil
	}
	return minDur(c.interval(), checkinEvery)
}

func minDur(a, b time.Duration) time.Duration {
	if b < a {
		a = b
	}
	if a < time.Second {
		a = time.Second
	}
	return a
}

// ---------- control API ----------

func (a *Agent) handler(token string) http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /status", a.apiStatus)
	m.HandleFunc("GET /fingerprint", a.apiFingerprint)
	m.HandleFunc("POST /register", a.apiRegister)
	m.HandleFunc("POST /sync", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		a.lastCheckin, a.lastQuery = time.Time{}, time.Time{}
		a.mu.Unlock()
		a.kick()
		ok(w)
	})
	m.HandleFunc("POST /settings", a.apiSettings)
	m.HandleFunc("POST /server", a.apiServer)
	m.HandleFunc("POST /forget", a.apiForget)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get("X-Agent-Token")
		if subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			jsonOut(w, 401, map[string]string{"error": "bad token"})
			return
		}
		m.ServeHTTP(w, r)
	})
}

func jsonOut(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
func ok(w http.ResponseWriter)              { jsonOut(w, 200, map[string]bool{"ok": true}) }
func fail(w http.ResponseWriter, err error) { jsonOut(w, 400, map[string]string{"error": err.Error()}) }

func (a *Agent) apiStatus(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	mode := "app"
	if a.system {
		mode = "system"
	}
	out := map[string]any{
		"version": version, "mode": mode, "os": osName(), "can_set_clock": a.canSet,
		"config_path": a.path, "registered": a.cfg != nil, "last_error": a.lastErr,
		"last_adjust": a.lastAdjust, "last_event": a.lastEvent, "history": a.history, "now_ms": time.Now().UnixMilli(),
	}
	if want, known := clock24(); known {
		out["clock24"] = want
	}
	if c := a.cfg; c != nil {
		st := c.Status
		if c.Key != nil {
			st = "approved"
		}
		out["server"], out["name"], out["id"], out["reg_status"] = c.Server, c.Name, c.ID, st
		out["fingerprint"] = c.Fingerprint // pinned server certificate (not secret; the Android admin view pins it too)
		out["status_text"] = statusText(st)
		out["ntp"], out["interval_sec"] = ntpAddr(c), int(c.interval().Seconds())
		out["set_clock"] = a.setClockAllowed()
		if c.Key != nil {
			out["key"] = map[string]any{"id": c.Key.ID, "type": c.Key.Type, "alg": keyAlg(c.Key.Type), "issued": c.Key.Issued}
		}
		if !a.lastCheckin.IsZero() {
			out["last_checkin_ms"] = a.lastCheckin.UnixMilli()
		}
	}
	if r := a.last; r != nil {
		out["last"] = map[string]any{
			"offset_ms": ms(r.Offset), "delay_ms": ms(r.Delay), "stratum": r.Stratum, "refid": r.RefIDText(),
			"leap": r.Leap, "at_ms": a.lastAt.UnixMilli(),
		}
	}
	jsonOut(w, 200, out)
}

func (a *Agent) apiFingerprint(w http.ResponseWriter, r *http.Request) {
	srv, _, err := normalizeServer(r.URL.Query().Get("server"))
	if err != nil {
		fail(w, err)
		return
	}
	fp, err := fetchFingerprint(srv)
	if err != nil {
		fail(w, err)
		return
	}
	jsonOut(w, 200, map[string]string{"server": srv, "fingerprint": fp})
}

// adminLogin is the computer administrator login the desktop app sends
// with requests that change which server the system time client trusts.
type adminLogin struct {
	AdminUser     string `json:"admin_user"`
	AdminPassword string `json:"admin_password"`
}

var errAdminNeeded = errors.New("admin login needed: enter the username and password of an administrator of this computer")

// checkAdmin guards the system agent: its control token is readable by every
// local user (so the app can show status), so registering it, pointing it at
// another server or forgetting its registration — which decides who sets
// this computer's clock — also needs an administrator's login.
func (a *Agent) checkAdmin(l adminLogin) error {
	if !a.system {
		return nil // the app's own agent: only that app has its token
	}
	if l.AdminUser == "" || l.AdminPassword == "" {
		return errAdminNeeded
	}
	a.mu.Lock()
	wait := time.Until(a.adminWait)
	a.mu.Unlock()
	if wait > 0 {
		return fmt.Errorf("too many wrong administrator logins — try again in %d s", int(wait.Seconds())+1)
	}
	err := checkComputerLogin(l.AdminUser, l.AdminPassword)
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		a.adminFails++
		if a.adminFails >= 5 {
			a.adminFails, a.adminWait = 0, time.Now().Add(5*time.Minute)
		}
		log.Printf("agent: refused a change to the system time client (administrator login: %v)", err)
		return fmt.Errorf("administrator login: %v", err)
	}
	a.adminFails = 0
	return nil
}

func (a *Agent) apiRegister(w http.ResponseWriter, r *http.Request) {
	var q struct {
		Server, Name, Username, Password, Fingerprint string
		adminLogin
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16384)).Decode(&q); err != nil {
		fail(w, err)
		return
	}
	if err := a.checkAdmin(q.adminLogin); err != nil {
		fail(w, err)
		return
	}
	c, err := registerCore(RegisterOpts{Server: q.Server, Name: q.Name, Username: q.Username,
		Password: q.Password, Fingerprint: q.Fingerprint})
	q.Password = ""
	if err != nil {
		fail(w, err)
		return
	}
	if err := saveCfg(a.path, c); err != nil {
		fail(w, err)
		return
	}
	a.mu.Lock()
	a.cfg, a.last, a.lastErr, a.lastEvent, a.history = c, nil, "", "", nil
	a.lastCheckin, a.lastQuery = time.Time{}, time.Time{}
	a.mu.Unlock()
	a.kick()
	jsonOut(w, 200, map[string]string{"id": c.ID, "status": c.Status, "status_text": statusText(c.Status)})
}

func (a *Agent) apiSettings(w http.ResponseWriter, r *http.Request) {
	var q struct {
		IntervalSec *int  `json:"interval_sec"`
		SetClock    *bool `json:"set_clock"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&q); err != nil {
		fail(w, err)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cfg == nil {
		fail(w, errNotRegistered)
		return
	}
	if q.IntervalSec != nil {
		v := min(max(*q.IntervalSec, 16), 3600)
		a.cfg.IntervalSec = v
	}
	if q.SetClock != nil {
		if *q.SetClock && !a.canSet {
			fail(w, errors.New("this agent can't set the clock (install the system time client, or run as admin/root)"))
			return
		}
		v := *q.SetClock
		a.cfg.SetClock = &v
	}
	a.save()
	a.kick()
	ok(w)
}

// apiServer changes the server address of a registered device.
func (a *Agent) apiServer(w http.ResponseWriter, r *http.Request) {
	var q struct {
		Server string
		adminLogin
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&q); err != nil {
		fail(w, err)
		return
	}
	if err := a.checkAdmin(q.adminLogin); err != nil {
		fail(w, err)
		return
	}
	a.mu.Lock()
	if a.cfg == nil {
		a.mu.Unlock()
		fail(w, errNotRegistered)
		return
	}
	c := *a.cfg
	a.mu.Unlock()
	if err := changeServer(&c, q.Server); err != nil {
		fail(w, err)
		return
	}
	a.mu.Lock()
	if a.cfg != nil && a.cfg.ID == c.ID {
		a.cfg.Server, a.cfg.NTPHost = c.Server, c.NTPHost
		a.save()
		a.lastCheckin, a.lastQuery = time.Time{}, time.Time{}
	}
	a.mu.Unlock()
	a.kick()
	ok(w)
}

func (a *Agent) apiForget(w http.ResponseWriter, r *http.Request) {
	var q adminLogin
	_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&q)
	if err := a.checkAdmin(q); err != nil {
		fail(w, err)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := os.Remove(a.path); err != nil && !os.IsNotExist(err) {
		fail(w, err)
		return
	}
	a.cfg, a.last, a.lastErr, a.lastAdjust, a.lastEvent, a.history = nil, nil, "", "", "", nil
	ok(w)
}
