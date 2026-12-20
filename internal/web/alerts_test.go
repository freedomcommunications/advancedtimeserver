package web

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/you/advntp/internal/store"
	"github.com/you/advntp/internal/timesource"
)

func TestAlertsNtfyAndRules(t *testing.T) {
	DataDir = t.TempDir()
	st, err := store.Open(DataDir)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var got []string
	ntfy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, r.Header.Get("Title")+" | "+r.Header.Get("Priority")+" | "+string(b))
		mu.Unlock()
	}))
	defer ntfy.Close()
	w := New(st, timesource.New(st), nil, 123)
	cfg := store.DefaultAlerts()
	cfg.NtfyURL = ntfy.URL + "/advntp-test"
	cfg.UnsyncedMin = 1
	if err := st.SetAlerts(cfg); err != nil {
		t.Fatal(err)
	}
	// a new client asks to register → sent straight away
	if _, err := st.Register("printer-relay", "pi", "linux/arm64", "10.10.0.9", "", nil); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	w.alerts.evaluate(now)
	// the server isn't synced (clock never ran): sent once it has lasted a minute
	w.alerts.evaluate(now.Add(30 * time.Second))
	mu.Lock()
	n1 := len(got)
	mu.Unlock()
	w.alerts.evaluate(now.Add(70 * time.Second))
	w.alerts.evaluate(now.Add(100 * time.Second)) // no repeat
	mu.Lock()
	defer mu.Unlock()
	if n1 != 1 || !strings.Contains(got[0], "New client waiting: printer-relay") {
		t.Fatalf("pending alert: %q", got)
	}
	if len(got) != 2 || !strings.Contains(got[1], "Time server not synchronized | high") {
		t.Fatalf("unsynced alert: %q", got)
	}
	if a := w.alerts.activeList(); len(a) != 2 {
		t.Fatalf("active: %+v", a)
	}
}

func TestSendMail(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	msg := make(chan string, 1)
	go func() { // a tiny SMTP server (no TLS, no login)
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		say := func(s string) { io.WriteString(c, s+"\r\n") }
		say("220 test")
		var data strings.Builder
		in := false
		for {
			l, err := r.ReadString('\n')
			if err != nil {
				return
			}
			if in {
				if l == ".\r\n" {
					in = false
					say("250 ok")
					msg <- data.String()
					continue
				}
				data.WriteString(l)
				continue
			}
			switch cmd := strings.ToUpper(strings.Fields(l)[0]); cmd {
			case "EHLO", "HELO":
				say("250 test")
			case "DATA":
				in = true
				say("354 go")
			case "QUIT":
				say("221 bye")
				return
			default:
				say("250 ok")
			}
		}
	}()
	host, port, _ := net.SplitHostPort(ln.Addr().String())
	cfg := store.AlertConfig{EmailTo: "me@example.com, ops@example.com", From: "ts@example.com", SMTPHost: host}
	cfg.SMTPPort, _ = strconv.Atoi(port)
	if err := sendMail(cfg, alertEvent{At: time.Now(), Subject: "radio is offline", Text: "radio hasn't checked in for 12 minutes."}); err != nil {
		t.Fatal(err)
	}
	m := <-msg
	if !strings.Contains(m, "Subject: [Advanced Time Server] radio is offline") || !strings.Contains(m, "To: me@example.com, ops@example.com") || !strings.Contains(m, "12 minutes") {
		t.Fatalf("mail:\n%s", m)
	}
	// with a login but no encryption, the password must not be sent
	cfg.SMTPUser, cfg.SMTPPass = "u", "secret"
	go func() {
		c, err := ln.Accept()
		if err == nil {
			io.WriteString(c, "220 test\r\n")
			r := bufio.NewReader(c)
			r.ReadString('\n')
			io.WriteString(c, "250 test\r\n")
			r.ReadString('\n')
			c.Close()
		}
	}()
	if err := sendMail(cfg, alertEvent{At: time.Now(), Subject: "x", Text: "y"}); err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("expected refusal without STARTTLS, got %v", err)
	}
}

func TestHistory(t *testing.T) {
	h := &history{path: t.TempDir() + "/h.json", series: map[string][]histPoint{}}
	now := time.Now()
	for i := 0; i < 30; i++ {
		h.add("c1", now.Add(time.Duration(-30+i)*time.Minute), float64(i%5)-2, true)
	}
	h.add("c1", now.Add(-time.Minute), 99, true) // same/older time: ignored
	if p := h.points("c1", now.Add(-time.Hour)); len(p) != 30 {
		t.Fatal("points", len(p))
	}
	sp := h.sparks(now)["c1"]
	if len(sp) != historyBins || sp[historyBins-1] == nil {
		t.Fatal("sparks")
	}
	h.dirty = true
	h.save()
	h2 := newHistory(strings.TrimSuffix(h.path, "/h.json"))
	_ = h2
}
