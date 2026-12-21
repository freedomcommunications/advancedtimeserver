// Package web serves the public clock page, the device API used by clients
// (registration, status, key delivery and rotation), and the
// password-protected admin panel.
package web

import (
	"context"
	"embed"
	"encoding/json"
	"io/fs"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/you/advntp/internal/server"
	"github.com/you/advntp/internal/store"
	"github.com/you/advntp/internal/timesource"
)

//go:embed static
var staticFS embed.FS

// Version is set by main and shown on the admin page.
var Version = "dev"

type Web struct {
	st      *store.Store
	clock   *timesource.Clock
	ntp     *server.NTPServer
	ntpPort int
	started time.Time

	mu       sync.Mutex
	sessions map[string]session
	fails    map[string][]time.Time
	nonces   map[string]time.Time  // check-in nonces seen recently (replay protection)
	jobs     map[string]*clientJob // client id → pushed update / reboot (memory only)

	hist   *history // 24 h offset history (graphs)
	alerts *alerter // notifications (phone push / email)
}

func New(st *store.Store, clock *timesource.Clock, ns *server.NTPServer, ntpPort int) *Web {
	w := &Web{st: st, clock: clock, ntp: ns, ntpPort: ntpPort, started: time.Now(),
		sessions: map[string]session{}, fails: map[string][]time.Time{}, nonces: map[string]time.Time{}, jobs: map[string]*clientJob{}}
	w.hist = newHistory(DataDir)
	w.alerts = newAlerter(w)
	go func() { // this server's own correction, once a minute
		for {
			s := clock.Status()
			if !s.LastSync.IsZero() {
				w.hist.add(serverSeries, time.Now(), s.OffsetMs, s.Synced)
			}
			time.Sleep(time.Minute)
		}
	}()
	return w
}

func (w *Web) Handler() http.Handler {
	sub, _ := fs.Sub(staticFS, "static")
	files := http.FileServer(http.FS(sub))
	m := http.NewServeMux()

	page := func(name string) http.HandlerFunc {
		return func(rw http.ResponseWriter, r *http.Request) {
			b, _ := fs.ReadFile(sub, name)
			rw.Header().Set("Content-Type", "text/html; charset=utf-8")
			rw.Write(b)
		}
	}
	m.HandleFunc("GET /{$}", page("index.html"))
	m.HandleFunc("GET /login", page("login.html"))
	m.HandleFunc("GET /admin", func(rw http.ResponseWriter, r *http.Request) {
		if !w.authed(r) {
			http.Redirect(rw, r, "/login", http.StatusFound)
			return
		}
		page("admin.html")(rw, r)
	})
	m.Handle("GET /static/", http.StripPrefix("/static/", files))

	// public API
	m.HandleFunc("GET /api/time", w.apiTime)
	// device API (see client_api.go): register (admin login required),
	// status (pending / blocked / approved + sealed key), signed check-in
	m.HandleFunc("POST /api/device/register", w.apiDeviceRegister)
	m.HandleFunc("POST /api/device/status", w.apiDeviceStatus)
	m.HandleFunc("POST /api/device/checkin", w.apiDeviceCheckin)
	m.HandleFunc("POST /api/device/update-file", w.apiDeviceUpdateFile)
	m.HandleFunc("POST /api/login", w.apiLogin)
	m.HandleFunc("POST /api/logout", w.apiLogout)

	// admin API
	a := func(h http.HandlerFunc) http.HandlerFunc { return w.requireAdmin(h) }
	m.HandleFunc("GET /api/admin/overview", a(w.apiOverview))
	m.HandleFunc("POST /api/admin/clients", a(w.apiAddClient))
	m.HandleFunc("POST /api/admin/clients/{id}/key", a(w.apiClientKey))
	m.HandleFunc("POST /api/admin/clients/{id}/{action}", a(w.apiClientAction))
	m.HandleFunc("POST /api/admin/keys/rekey", a(w.apiRekey))
	m.HandleFunc("POST /api/admin/keys/master", a(w.apiNewMaster))
	m.HandleFunc("POST /api/admin/keys/master/{v}/{action}", a(w.apiMasterAction))
	m.HandleFunc("POST /api/admin/settings", a(w.apiSettings))
	m.HandleFunc("POST /api/admin/relays/{id}/networks", a(w.apiRelayNets))
	m.HandleFunc("GET /api/admin/history", a(w.apiHistory))
	m.HandleFunc("GET /api/admin/alerts", a(w.apiAlerts))
	m.HandleFunc("POST /api/admin/alerts", a(w.apiAlertsSave))
	m.HandleFunc("POST /api/admin/alerts/test", a(w.apiAlertsTest))
	m.HandleFunc("GET /api/admin/gps/devices", a(w.apiGPSDevices))
	m.HandleFunc("POST /api/admin/gps/device", a(w.apiGPSSetDevice))
	m.HandleFunc("POST /api/admin/password", a(w.apiPassword))
	m.HandleFunc("POST /api/admin/backup", a(w.apiBackup))
	m.HandleFunc("POST /api/admin/restore", a(w.apiRestore))
	m.HandleFunc("POST /api/admin/update", a(w.apiUpdateUpload))
	m.HandleFunc("POST /api/admin/client-update", a(w.apiClientUpdateUpload))
	m.HandleFunc("POST /api/admin/client-update/push", a(w.apiClientUpdatePush))
	m.HandleFunc("POST /api/admin/client-jobs/reboot", a(w.apiClientReboot))
	m.HandleFunc("POST /api/admin/client-jobs/cancel", a(w.apiClientJobCancel))
	m.HandleFunc("GET /api/admin/update", a(func(rw http.ResponseWriter, r *http.Request) { writeJSON(rw, 200, w.updateStatus()) }))
	m.HandleFunc("POST /api/admin/users", a(w.apiAddUser))
	m.HandleFunc("POST /api/admin/users/{name}/{action}", a(w.apiUserAction))
	m.HandleFunc("POST /api/admin/macs/{mac}/unblock", a(func(rw http.ResponseWriter, r *http.Request) {
		if err := w.st.UnblockMAC(r.PathValue("mac")); err != nil {
			errJSON(rw, 400, err.Error())
			return
		}
		writeJSON(rw, 200, map[string]any{"ok": true})
	}))
	m.HandleFunc("POST /api/admin/rejected/clear", a(func(rw http.ResponseWriter, r *http.Request) {
		w.ntp.ClearRejected()
		writeJSON(rw, 200, map[string]any{"ok": true})
	}))

	return secureHeaders(m)
}

func secureHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("X-Content-Type-Options", "nosniff")
		rw.Header().Set("X-Frame-Options", "DENY")
		rw.Header().Set("Referrer-Policy", "no-referrer")
		// scripts only from our own files: no inline script, so injected
		// markup can never run code
		rw.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		rw.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
		rw.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		if r.TLS != nil {
			rw.Header().Set("Strict-Transport-Security", "max-age=31536000")
		}
		h.ServeHTTP(rw, r)
	})
}

func writeJSON(rw http.ResponseWriter, code int, v any) {
	rw.Header().Set("Content-Type", "application/json")
	rw.Header().Set("Cache-Control", "no-store")
	rw.WriteHeader(code)
	_ = json.NewEncoder(rw).Encode(v)
}

func errJSON(rw http.ResponseWriter, code int, msg string) {
	writeJSON(rw, code, map[string]string{"error": msg})
}

func readJSON(r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(nil, r.Body, 64*1024)
	return json.NewDecoder(r.Body).Decode(v)
}

func clientIP(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

// ---------- public ----------

func (w *Web) apiTime(rw http.ResponseWriter, r *http.Request) {
	now := w.clock.Now()
	s := w.clock.Status()
	writeJSON(rw, 200, map[string]any{
		"unix_ms":     float64(now.UnixNano()) / 1e6,
		"iso":         now.UTC().Format(time.RFC3339Nano),
		"synced":      s.Synced,
		"source":      s.Active,
		"stratum":     s.Stratum,
		"refid":       s.RefID,
		"server_name": w.st.Settings().ServerName,
	})
}

func clean(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		s = s[:n]
	}
	return s
}

// loginKey groups failed logins by address; IPv6 by /64, since one machine
// normally has a whole /64 to pick addresses from.
func loginKey(ip string) string {
	a := net.ParseIP(ip)
	if a == nil || a.To4() != nil {
		return ip
	}
	return a.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

// loginLocked reports whether ip has too many recent failed logins.
func (w *Web) loginLocked(ip string) bool {
	k := loginKey(ip)
	w.mu.Lock()
	defer w.mu.Unlock()
	var recent []time.Time
	for _, t := range w.fails[k] {
		if time.Since(t) < 10*time.Minute {
			recent = append(recent, t)
		}
	}
	if len(recent) == 0 {
		delete(w.fails, k)
	} else {
		w.fails[k] = recent
	}
	return len(recent) >= 5
}

func (w *Web) loginFailed(ip string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.fails) > 10000 { // keep memory bounded: forget entries that expired
		for k, ts := range w.fails {
			if len(ts) == 0 || time.Since(ts[len(ts)-1]) > 10*time.Minute {
				delete(w.fails, k)
			}
		}
	}
	k := loginKey(ip)
	w.fails[k] = append(w.fails[k], time.Now())
}

// pruneSessions drops expired admin sessions (called on each login).
func (w *Web) pruneSessionsLocked() {
	now := time.Now()
	for t, s := range w.sessions {
		if now.After(s.exp) {
			delete(w.sessions, t)
		}
	}
}

// ---------- auth ----------

const cookieName = "advntp_session"

type session struct {
	user string
	exp  time.Time
}

type ctxKey struct{}

// sessionUser returns the logged-in admin, or "" (also when the user was
// deleted or is no longer an admin since logging in).
func (w *Web) sessionUser(r *http.Request) string {
	ck, err := r.Cookie(cookieName)
	if err != nil {
		return ""
	}
	w.mu.Lock()
	sess, ok := w.sessions[ck.Value]
	if !ok || time.Now().After(sess.exp) {
		delete(w.sessions, ck.Value)
		w.mu.Unlock()
		return ""
	}
	sess.exp = time.Now().Add(12 * time.Hour) // sliding expiry
	w.sessions[ck.Value] = sess
	w.mu.Unlock()
	if w.st.UserRole(sess.user) != store.RoleAdmin {
		return ""
	}
	return sess.user
}

func (w *Web) authed(r *http.Request) bool { return w.sessionUser(r) != "" }

// endSessions logs a user out everywhere (deleted user, changed password).
func (w *Web) endSessions(user, keep string) {
	w.mu.Lock()
	for t, s := range w.sessions {
		if s.user == user && t != keep {
			delete(w.sessions, t)
		}
	}
	w.mu.Unlock()
}

func (w *Web) requireAdmin(h http.HandlerFunc) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		user := w.sessionUser(r)
		if user == "" {
			errJSON(rw, 401, "login required")
			return
		}
		// CSRF guard: browsers won't send this custom header cross-site
		// without a CORS preflight, which we never approve.
		if r.Method != http.MethodGet && r.Header.Get("X-Requested-With") != "advntp" {
			errJSON(rw, 403, "missing CSRF header")
			return
		}
		h(rw, r.WithContext(context.WithValue(r.Context(), ctxKey{}, user)))
	}
}

func currentUser(r *http.Request) string {
	u, _ := r.Context().Value(ctxKey{}).(string)
	return u
}

func (w *Web) apiLogin(rw http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if w.loginLocked(ip) {
		errJSON(rw, 429, "too many failed logins, try again in 10 minutes")
		return
	}
	var q struct{ Username, Password string }
	if err := readJSON(r, &q); err != nil {
		errJSON(rw, 400, "bad request")
		return
	}
	role, ok := w.st.CheckLogin(q.Username, q.Password)
	if !ok {
		w.loginFailed(ip)
		log.Printf("web: failed admin login from %s", ip)
		errJSON(rw, 401, "wrong username or password")
		return
	}
	if role != store.RoleAdmin {
		errJSON(rw, 403, "this account can only register devices, not use the admin pages")
		return
	}
	log.Printf("web: %s logged in from %s", q.Username, ip)
	tok := store.RandHex(32)
	w.mu.Lock()
	w.pruneSessionsLocked()
	w.sessions[tok] = session{user: q.Username, exp: time.Now().Add(12 * time.Hour)}
	delete(w.fails, loginKey(ip))
	w.mu.Unlock()
	http.SetCookie(rw, &http.Cookie{Name: cookieName, Value: tok, Path: "/", HttpOnly: true,
		Secure: r.TLS != nil, SameSite: http.SameSiteStrictMode, MaxAge: 12 * 3600})
	writeJSON(rw, 200, map[string]any{"ok": true})
}

func (w *Web) apiLogout(rw http.ResponseWriter, r *http.Request) {
	if ck, err := r.Cookie(cookieName); err == nil {
		w.mu.Lock()
		delete(w.sessions, ck.Value)
		w.mu.Unlock()
	}
	http.SetCookie(rw, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1})
	writeJSON(rw, 200, map[string]any{"ok": true})
}

// ---------- admin ----------

func (w *Web) apiSettings(rw http.ResponseWriter, r *http.Request) {
	s := w.st.Settings()
	if err := readJSON(r, &s); err != nil {
		errJSON(rw, 400, "bad settings")
		return
	}
	switch s.Source {
	case "internet", "gps", "local":
	default:
		errJSON(rw, 400, "source must be internet, gps or local")
		return
	}
	var srv []string
	for _, x := range s.InternetServers {
		x = strings.TrimSpace(x)
		if host, nts := strings.CutPrefix(x, "nts:"); nts {
			host = strings.TrimSpace(strings.TrimPrefix(host, "//"))
			if host == "" {
				errJSON(rw, 400, "write a server name after nts:, e.g. nts:time.cloudflare.com")
				return
			}
			x = "nts:" + host
		}
		if x != "" {
			srv = append(srv, x)
		}
	}
	if len(srv) > 12 {
		errJSON(rw, 400, "use at most 12 internet time servers")
		return
	}
	if len(srv) == 0 && (s.Source == "internet" || s.GPSFallback) {
		errJSON(rw, 400, "add at least one internet time server")
		return
	}
	s.InternetServers = srv
	if s.PollSeconds < 16 {
		s.PollSeconds = 16
	}
	if s.LocalStratum < 1 || s.LocalStratum > 15 {
		s.LocalStratum = 10
	}
	if s.DenyMode != "kod" {
		s.DenyMode = "drop"
	}
	s.ServerName = clean(s.ServerName, 64)
	if err := w.st.SetSettings(s); err != nil {
		errJSON(rw, 500, err.Error())
		return
	}
	w.clock.Kick()
	writeJSON(rw, 200, map[string]any{"ok": true})
}

// apiPassword changes the logged-in user's own password.
func (w *Web) apiPassword(rw http.ResponseWriter, r *http.Request) {
	var q struct{ Current, New string }
	if err := readJSON(r, &q); err != nil {
		errJSON(rw, 400, "bad request")
		return
	}
	me := currentUser(r)
	if _, ok := w.st.CheckLogin(me, q.Current); !ok {
		errJSON(rw, 401, "current password is wrong")
		return
	}
	if err := w.st.SetPassword(me, q.New); err != nil {
		errJSON(rw, 400, err.Error())
		return
	}
	ck, _ := r.Cookie(cookieName)
	w.endSessions(me, ck.Value) // log out other browsers
	writeJSON(rw, 200, map[string]any{"ok": true})
}

func (w *Web) apiAddUser(rw http.ResponseWriter, r *http.Request) {
	var q struct{ Username, Password, Role string }
	if err := readJSON(r, &q); err != nil {
		errJSON(rw, 400, "bad request")
		return
	}
	if err := w.st.AddUser(strings.TrimSpace(q.Username), q.Password, q.Role); err != nil {
		errJSON(rw, 400, err.Error())
		return
	}
	log.Printf("web: %s added user %s (%s)", currentUser(r), q.Username, q.Role)
	writeJSON(rw, 200, map[string]any{"ok": true})
}

func (w *Web) apiUserAction(rw http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var q struct{ Password string }
	_ = readJSON(r, &q)
	var err error
	switch r.PathValue("action") {
	case "delete":
		if name == currentUser(r) {
			errJSON(rw, 400, "you can't delete yourself — log in as another admin to do that")
			return
		}
		if err = w.st.DeleteUser(name); err == nil {
			w.endSessions(name, "")
			log.Printf("web: %s deleted user %s", currentUser(r), name)
		}
	case "password":
		if err = w.st.SetPassword(name, q.Password); err == nil {
			w.endSessions(name, "")
			log.Printf("web: %s reset the password of %s", currentUser(r), name)
		}
	default:
		errJSON(rw, 404, "unknown action")
		return
	}
	if err != nil {
		errJSON(rw, 400, err.Error())
		return
	}
	writeJSON(rw, 200, map[string]any{"ok": true})
}
