package web

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/you/advntp/internal/update"
)

// Web updates. The web process (unprivileged) only verifies and stages the
// file; a root systemd job (advntp-updater.path → "advntpd apply-update")
// verifies it again, swaps the program, restarts it and reboots if asked.
//
//	<data>/updates/pending.advntp   staged update
//	<data>/updates/ready            trigger for advntp-updater.path
//	<data>/updates/status.json      progress, written by both sides

// DataDir is set by main.
var DataDir = "/var/lib/advntp"

type UpdateStatus struct {
	State   string    `json:"state"` // idle | queued | applying | applied | failed
	Version string    `json:"version,omitempty"`
	Message string    `json:"message,omitempty"`
	By      string    `json:"by,omitempty"`
	At      time.Time `json:"at"`
	Reboot  bool      `json:"reboot,omitempty"`
}

func updatesDir() string { return filepath.Join(DataDir, "updates") }

// WriteUpdateStatus is shared with "advntpd apply-update".
func WriteUpdateStatus(s UpdateStatus) {
	s.At = time.Now()
	b, _ := json.MarshalIndent(s, "", "  ")
	_ = os.MkdirAll(updatesDir(), 0o755)
	tmp := filepath.Join(updatesDir(), "status.json.tmp")
	if os.WriteFile(tmp, b, 0o644) == nil {
		_ = os.Rename(tmp, filepath.Join(updatesDir(), "status.json"))
	}
}

func ReadUpdateStatus() UpdateStatus {
	var s UpdateStatus
	b, err := os.ReadFile(filepath.Join(updatesDir(), "status.json"))
	if err != nil || json.Unmarshal(b, &s) != nil {
		return UpdateStatus{State: "idle"}
	}
	return s
}

func (w *Web) updateStatus() map[string]any {
	s := ReadUpdateStatus()
	waiting := false
	if s.State == "queued" && time.Since(s.At) > 45*time.Second {
		if _, err := os.Stat(filepath.Join(updatesDir(), "ready")); err == nil {
			waiting = true // nobody picked it up: updater unit missing?
		}
	}
	return map[string]any{
		"status": s, "current": Version, "key_ok": update.PublicKey() != nil,
		"updater_missing": waiting,
	}
}

func (w *Web) apiUpdateUpload(rw http.ResponseWriter, r *http.Request) {
	if s := ReadUpdateStatus(); (s.State == "queued" || s.State == "applying") && time.Since(s.At) < 2*time.Minute {
		errJSON(rw, 409, "an update is already being applied")
		return
	}
	r.Body = http.MaxBytesReader(rw, r.Body, update.MaxSize+1<<20)
	f, _, err := r.FormFile("file")
	if err != nil {
		errJSON(rw, 400, "no file received (max 200 MB)")
		return
	}
	defer f.Close()
	if err := os.MkdirAll(updatesDir(), 0o755); err != nil {
		errJSON(rw, 500, err.Error())
		return
	}
	tmp := filepath.Join(updatesDir(), "upload.tmp")
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		errJSON(rw, 500, err.Error())
		return
	}
	_, err = io.Copy(out, f)
	out.Close()
	if err != nil {
		os.Remove(tmp)
		errJSON(rw, 400, "upload failed: "+err.Error())
		return
	}
	m, err := update.Open(tmp, "")
	if err == nil && !update.Newer(m.Version, Version) {
		err = errors.New("this server already runs " + Version + "; the file is " + m.Version + " (only newer versions are accepted)")
	}
	if err != nil {
		os.Remove(tmp)
		log.Printf("update: %s uploaded a rejected file: %v", currentUser(r), err)
		errJSON(rw, 400, err.Error())
		return
	}
	if err := os.Rename(tmp, filepath.Join(updatesDir(), "pending.advntp")); err != nil {
		errJSON(rw, 500, err.Error())
		return
	}
	WriteUpdateStatus(UpdateStatus{State: "queued", Version: m.Version, By: currentUser(r), Reboot: m.Reboot,
		Message: "verified — installing"})
	_ = os.WriteFile(filepath.Join(updatesDir(), "ready"), []byte(m.Version), 0o644)
	log.Printf("update: %s uploaded %s (signature OK), handing to updater", currentUser(r), m.Version)
	writeJSON(rw, 200, map[string]any{"ok": true, "version": m.Version, "reboot": m.Reboot, "notes": m.Notes})
}
