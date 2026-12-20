package web

import (
	"bytes"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/you/advntp/internal/store"
)

// Alerts: every 30 seconds the server looks for problems (a client offline
// or off time, the server itself not synchronized, GPS without a fix, a new
// client waiting, a relay not serving). A problem that lasts longer than its
// limit sends one notification — phone push through ntfy and/or email — and,
// if wanted, another when it's back to normal. Recent events are kept for the
// Settings → Alerts page; active problems show on the Dashboard.

type alertEvent struct {
	At      time.Time `json:"at"`
	Kind    string    `json:"kind"`  // offline, drift, unsynced, gps, pending, relay, test
	Level   string    `json:"level"` // problem | ok | test
	Subject string    `json:"subject"`
	Text    string    `json:"text"`
	Sent    []string  `json:"sent,omitempty"` // channels that took it
	Errors  []string  `json:"errors,omitempty"`
}

type activeAlert struct {
	Key     string    `json:"key"`
	Kind    string    `json:"kind"`
	Subject string    `json:"subject"`
	Text    string    `json:"text"`
	Since   time.Time `json:"since"`
	Sent    bool      `json:"sent"` // passed its time limit and was sent
}

type condition struct {
	kind, subject, text string
	hold                time.Duration // must last this long before sending
	noRecover           bool          // no "back to normal" message (e.g. new registration)
}

type alerter struct {
	w      *Web
	mu     sync.Mutex
	since  map[string]time.Time
	fired  map[string]bool
	active map[string]condition
	logs   []alertEvent
	httpc  *http.Client
}

func newAlerter(w *Web) *alerter {
	a := &alerter{w: w, since: map[string]time.Time{}, fired: map[string]bool{}, active: map[string]condition{},
		httpc: &http.Client{Timeout: 15 * time.Second}}
	go func() {
		time.Sleep(90 * time.Second) // let clients check in after a server restart
		for {
			a.evaluate(time.Now())
			time.Sleep(30 * time.Second)
		}
	}()
	return a
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

func minutes(d time.Duration) string {
	m := int(d.Round(time.Minute) / time.Minute)
	if m < 60 {
		return plural(m, "minute", "minutes")
	}
	h := float64(d) / float64(time.Hour)
	return strconv.FormatFloat(math.Round(h*10)/10, 'f', -1, 64) + " hours"
}

// conditions: everything wrong right now.
func (a *alerter) conditions(cfg store.AlertConfig, now time.Time) map[string]condition {
	out := map[string]condition{}
	st := a.w.clock.Status()
	set := a.w.st.Settings()
	if cfg.Unsynced && !st.Synced {
		why := "it has no working time source"
		if st.LastError != "" {
			why = st.LastError
		}
		out["unsynced"] = condition{kind: "unsynced", subject: "Time server not synchronized",
			text: "The time server isn't synchronized (" + why + "). Clients are told not to trust it until it is.",
			hold: time.Duration(max(cfg.UnsyncedMin, 1)) * time.Minute}
	}
	if cfg.GPSFix && set.Source == "gps" && st.GPS.Mode < 2 {
		t := "The GPS has no fix"
		if !st.GPS.Connected {
			t = "The server can't reach the GPS (gpsd)"
		}
		if !st.GPS.LastFixAt.IsZero() {
			t += ", last good fix " + minutes(now.Sub(st.GPS.LastFixAt)) + " ago"
		}
		if set.GPSFallback {
			t += ". The server is using the internet servers meanwhile."
		} else {
			t += "."
		}
		out["gps"] = condition{kind: "gps", subject: "GPS lost its fix", text: t, hold: time.Duration(max(cfg.GPSFixMin, 1)) * time.Minute}
	}
	for _, c := range a.w.st.Clients() {
		if c.Status == store.Pending {
			if cfg.Pending && !c.Manual {
				out["pending:"+c.ID] = condition{kind: "pending", subject: "New client waiting: " + c.Name,
					text: fmt.Sprintf("%q (%s, from %s) asked to register. Approve or block it on the Clients page.", c.Name, c.OS, c.RequestIP), noRecover: true}
			}
			continue
		}
		if c.Status != store.Approved || c.Manual || c.Report == nil {
			continue
		}
		v := viewOf(c)
		r := c.Report
		if cfg.Offline && !v.Alive {
			gone := now.Sub(v.LastHeard)
			if gone >= time.Duration(max(cfg.OfflineMin, 1))*time.Minute {
				out["offline:"+c.ID] = condition{kind: "offline", subject: c.Name + " is offline",
					text: fmt.Sprintf("%s hasn't checked in for %s (last seen from %s).", c.Name, minutes(gone), c.LastIP)}
			}
			continue
		}
		if cfg.Drift && cfg.DriftMs > 0 && !r.LastSync.IsZero() && now.Sub(r.LastSync) < 15*time.Minute && math.Abs(r.OffsetMs) > cfg.DriftMs {
			dir := "behind"
			if r.OffsetMs < 0 {
				dir = "ahead of"
			}
			out["drift:"+c.ID] = condition{kind: "drift", subject: c.Name + " is off time",
				text: fmt.Sprintf("%s's clock is %.1f ms %s the server (limit %.0f ms).", c.Name, math.Abs(r.OffsetMs), dir, cfg.DriftMs),
				hold: 2 * time.Minute}
		}
		if cfg.Relay && r.Mode == "relay" && r.Relay != nil && (r.Relay.Error != "" || !r.Relay.Serving) {
			why := r.Relay.Error
			if why == "" {
				why = "it isn't listening on port 123"
			}
			out["relay:"+c.ID] = condition{kind: "relay", subject: "Relay " + c.Name + " isn't serving time",
				text: "The relay " + c.Name + " can't serve time to its network: " + why + ".", hold: 5 * time.Minute}
		}
	}
	return out
}

func (a *alerter) evaluate(now time.Time) {
	cfg := a.w.st.Alerts()
	conds := a.conditions(cfg, now)
	var send []alertEvent
	a.mu.Lock()
	for k, c := range conds {
		if _, ok := a.since[k]; !ok {
			a.since[k] = now
		}
		if !a.fired[k] && now.Sub(a.since[k]) >= c.hold {
			a.fired[k] = true
			send = append(send, alertEvent{At: now, Kind: c.kind, Level: "problem", Subject: c.subject, Text: c.text})
		}
	}
	for k := range a.since {
		if _, still := conds[k]; still {
			continue
		}
		prev := a.active[k]
		if a.fired[k] && cfg.Recovered && !prev.noRecover {
			send = append(send, alertEvent{At: now, Kind: prev.kind, Level: "ok", Subject: "Back to normal: " + strings.TrimSuffix(prev.subject, " is offline"),
				Text: text(prev, now.Sub(a.since[k]))})
		}
		delete(a.since, k)
		delete(a.fired, k)
	}
	a.active = conds
	a.mu.Unlock()
	for _, e := range send {
		a.deliver(cfg, e)
	}
}

func text(c condition, lasted time.Duration) string {
	switch c.kind {
	case "offline":
		return strings.TrimSuffix(c.subject, " is offline") + " is checking in again (it was offline for about " + minutes(lasted) + ")."
	case "drift":
		return strings.TrimSuffix(c.subject, " is off time") + "'s clock is back within the limit."
	case "unsynced":
		return "The time server is synchronized again."
	case "gps":
		return "The GPS has a fix again."
	case "relay":
		return "The relay is serving time again."
	}
	return "Resolved."
}

// deliver sends one event to every configured channel and logs it.
func (a *alerter) deliver(cfg store.AlertConfig, e alertEvent) {
	if cfg.NtfyURL != "" {
		if err := a.sendNtfy(cfg, e); err != nil {
			e.Errors = append(e.Errors, "phone push: "+err.Error())
		} else {
			e.Sent = append(e.Sent, "phone push")
		}
	}
	if cfg.EmailTo != "" && cfg.SMTPHost != "" {
		if err := sendMail(cfg, e); err != nil {
			e.Errors = append(e.Errors, "email: "+err.Error())
		} else {
			e.Sent = append(e.Sent, "email")
		}
	}
	if len(e.Sent) == 0 && len(e.Errors) == 0 {
		e.Errors = []string{"no phone push or email set up"}
	}
	log.Printf("alert: %s — %s (sent: %v, errors: %v)", e.Subject, e.Text, e.Sent, e.Errors)
	a.mu.Lock()
	a.logs = append(a.logs, e)
	if len(a.logs) > 100 {
		a.logs = a.logs[len(a.logs)-100:]
	}
	a.mu.Unlock()
}

func (a *alerter) sendNtfy(cfg store.AlertConfig, e alertEvent) error {
	u, err := url.Parse(cfg.NtfyURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || strings.Trim(u.Path, "/") == "" {
		return errors.New("the ntfy address must look like https://ntfy.sh/your-topic")
	}
	req, _ := http.NewRequest("POST", u.String(), strings.NewReader(e.Text))
	req.Header.Set("Title", a.w.st.Settings().ServerName+": "+e.Subject)
	switch e.Level {
	case "problem":
		req.Header.Set("Priority", "high")
		req.Header.Set("Tags", "warning")
	case "ok":
		req.Header.Set("Tags", "white_check_mark")
	default:
		req.Header.Set("Tags", "bell")
	}
	if cfg.NtfyToken != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.NtfyToken)
	}
	resp, err := a.httpc.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("ntfy answered %s", resp.Status)
	}
	return nil
}

func sendMail(cfg store.AlertConfig, e alertEvent) error {
	from := cfg.From
	if from == "" {
		from = cfg.SMTPUser
	}
	fa, err := mail.ParseAddress(from)
	if err != nil {
		return errors.New("the From address isn't valid")
	}
	var to []string
	for _, t := range strings.Split(cfg.EmailTo, ",") {
		if t = strings.TrimSpace(t); t == "" {
			continue
		}
		ta, err := mail.ParseAddress(t)
		if err != nil {
			return fmt.Errorf("%q isn't a valid email address", t)
		}
		to = append(to, ta.Address)
	}
	if len(to) == 0 {
		return errors.New("no address to send to")
	}
	port := cfg.SMTPPort
	if port == 0 {
		port = 587
	}
	addr := net.JoinHostPort(cfg.SMTPHost, strconv.Itoa(port))
	tlsCfg := &tls.Config{ServerName: cfg.SMTPHost}
	var c *smtp.Client
	var conn net.Conn
	if port == 465 { // TLS from the start
		if conn, err = tls.DialWithDialer(&net.Dialer{Timeout: 15 * time.Second}, "tcp", addr, tlsCfg); err != nil {
			return err
		}
		_ = conn.SetDeadline(time.Now().Add(45 * time.Second))
		if c, err = smtp.NewClient(conn, cfg.SMTPHost); err != nil {
			conn.Close()
			return err
		}
	} else {
		if conn, err = net.DialTimeout("tcp", addr, 15*time.Second); err != nil {
			return err
		}
		_ = conn.SetDeadline(time.Now().Add(45 * time.Second))
		if c, err = smtp.NewClient(conn, cfg.SMTPHost); err != nil {
			conn.Close()
			return err
		}
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err := c.StartTLS(tlsCfg); err != nil {
				c.Close()
				return err
			}
		} else if cfg.SMTPUser != "" {
			c.Close()
			return errors.New("the mail server doesn't offer encryption (STARTTLS), so the password isn't sent — use port 465 or 587")
		}
	}
	defer c.Close()
	if cfg.SMTPUser != "" {
		if err := c.Auth(smtp.PlainAuth("", cfg.SMTPUser, cfg.SMTPPass, cfg.SMTPHost)); err != nil {
			return fmt.Errorf("login failed: %v", err)
		}
	}
	if err := c.Mail(fa.Address); err != nil {
		return err
	}
	for _, t := range to {
		if err := c.Rcpt(t); err != nil {
			return err
		}
	}
	wc, err := c.Data()
	if err != nil {
		return err
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n%s\r\n",
		fa.String(), strings.Join(to, ", "), mimeHeader("[Advanced Time Server] "+e.Subject), e.At.Format(time.RFC1123Z), e.Text)
	if _, err := wc.Write(b.Bytes()); err != nil {
		return err
	}
	if err := wc.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// mimeHeader encodes non-ASCII subjects.
func mimeHeader(s string) string {
	for _, r := range s {
		if r > 127 {
			return mimeQ(s)
		}
	}
	return s
}

func mimeQ(s string) string {
	return "=?utf-8?q?" + strings.NewReplacer("=", "=3D", "?", "=3F", "_", "=5F", " ", "_").Replace(qp(s)) + "?="
}

func qp(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if c > 127 {
			fmt.Fprintf(&b, "=%02X", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// ---------- API ----------

// alertsView hides the stored password / token.
func alertsView(c store.AlertConfig) map[string]any {
	hasPass, hasTok := c.SMTPPass != "", c.NtfyToken != ""
	c.SMTPPass, c.NtfyToken = "", ""
	return map[string]any{"config": c, "has_smtp_pass": hasPass, "has_ntfy_token": hasTok}
}

func (w *Web) apiAlerts(rw http.ResponseWriter, r *http.Request) {
	a := w.alerts
	a.mu.Lock()
	logs := append([]alertEvent(nil), a.logs...)
	a.mu.Unlock()
	sort.Slice(logs, func(i, j int) bool { return logs[i].At.After(logs[j].At) })
	out := alertsView(w.st.Alerts())
	out["log"] = logs
	out["active"] = w.alerts.activeList()
	writeJSON(rw, 200, out)
}

func (a *alerter) activeList() []activeAlert {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := []activeAlert{}
	for k, c := range a.active {
		out = append(out, activeAlert{Key: k, Kind: c.kind, Subject: c.subject, Text: c.text, Since: a.since[k], Sent: a.fired[k]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Since.Before(out[j].Since) })
	return out
}

func (w *Web) apiAlertsSave(rw http.ResponseWriter, r *http.Request) {
	var q struct {
		store.AlertConfig
		ClearSMTPPass  bool `json:"clear_smtp_pass"`
		ClearNtfyToken bool `json:"clear_ntfy_token"`
	}
	if err := readJSON(r, &q); err != nil {
		errJSON(rw, 400, "bad request")
		return
	}
	n, old := q.AlertConfig, w.st.Alerts()
	// password and token are write-only: empty keeps the stored one
	if n.SMTPPass == "" && !q.ClearSMTPPass {
		n.SMTPPass = old.SMTPPass
	}
	if n.NtfyToken == "" && !q.ClearNtfyToken {
		n.NtfyToken = old.NtfyToken
	}
	n.NtfyURL, n.SMTPHost, n.EmailTo, n.From, n.SMTPUser = strings.TrimSpace(n.NtfyURL), strings.TrimSpace(n.SMTPHost), strings.TrimSpace(n.EmailTo), strings.TrimSpace(n.From), strings.TrimSpace(n.SMTPUser)
	if n.NtfyURL != "" {
		if u, err := url.Parse(n.NtfyURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || strings.Trim(u.Path, "/") == "" {
			errJSON(rw, 400, "the ntfy address must look like https://ntfy.sh/your-topic")
			return
		}
	}
	if n.SMTPPort < 0 || n.SMTPPort > 65535 {
		errJSON(rw, 400, "bad mail server port")
		return
	}
	for _, v := range []*int{&n.OfflineMin, &n.UnsyncedMin, &n.GPSFixMin} {
		if *v < 1 {
			*v = 1
		} else if *v > 1440 {
			*v = 1440
		}
	}
	if n.DriftMs < 1 {
		n.DriftMs = 1
	}
	if err := w.st.SetAlerts(n); err != nil {
		errJSON(rw, 500, err.Error())
		return
	}
	log.Printf("alerts: settings changed by %s", currentUser(r))
	writeJSON(rw, 200, alertsView(n))
}

func (w *Web) apiAlertsTest(rw http.ResponseWriter, r *http.Request) {
	cfg := w.st.Alerts()
	if cfg.NtfyURL == "" && (cfg.EmailTo == "" || cfg.SMTPHost == "") {
		errJSON(rw, 400, "set up phone push or email first, and save")
		return
	}
	e := alertEvent{At: time.Now(), Kind: "test", Level: "test", Subject: "Test notification",
		Text: "This is a test from Advanced Time Server, sent by " + currentUser(r) + ". Alerts will arrive like this."}
	w.alerts.deliver(cfg, e)
	w.alerts.mu.Lock()
	last := w.alerts.logs[len(w.alerts.logs)-1]
	w.alerts.mu.Unlock()
	writeJSON(rw, 200, map[string]any{"sent": last.Sent, "errors": last.Errors})
}
