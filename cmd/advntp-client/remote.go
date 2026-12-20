package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/you/advntp/internal/keys"
	"github.com/you/advntp/internal/update"
)

// Pushed updates and reboots (server: internal/web/client_update.go).
//
// Only the system time client on Linux and Windows takes them: it runs as
// root / SYSTEM, so it can replace its own program and reboot the machine.
// Before installing, it checks the computer login the admin typed against
// this machine's own accounts (must be an administrator), downloads the
// update, checks the release signature itself and test-runs the new program.
// Progress is kept in update-state.json and reported in every check-in.

type remoteCmd struct {
	ID      string       `json:"id"`
	Kind    string       `json:"kind"` // update | reboot
	Version string       `json:"version"`
	SHA256  string       `json:"sha256"`
	Size    int64        `json:"size"`
	Creds   *keys.Sealed `json:"creds"`
}

type updateState struct {
	Job          string    `json:"job"`
	State        string    `json:"state"` // working | restarting | updated | failed | rebooting | rebooted
	Msg          string    `json:"msg"`
	From         string    `json:"from,omitempty"`
	To           string    `json:"to,omitempty"`
	RebootNeeded bool      `json:"reboot_needed,omitempty"`
	Boot         string    `json:"boot,omitempty"` // boot id when written
	At           time.Time `json:"at"`
}

func remoteCapable() bool {
	return runtime.GOOS == "linux" || runtime.GOOS == "windows" || runtime.GOOS == "darwin"
}

func updateStatePath() string { return filepath.Join(systemDir(), "update-state.json") }

func loadUpdateState() updateState {
	var s updateState
	if b, err := os.ReadFile(updateStatePath()); err == nil {
		_ = json.Unmarshal(b, &s)
	}
	return s
}

func saveUpdateState(s updateState) {
	s.At = time.Now()
	if s.Boot == "" {
		s.Boot = bootID()
	}
	b, _ := json.MarshalIndent(s, "", "  ")
	tmp := updateStatePath() + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, updateStatePath())
	}
}

// settleUpdateState runs when the system agent starts: it turns "restarting"
// into updated/failed (did the new version start?) and notices a reboot.
func settleUpdateState() {
	s := loadUpdateState()
	if s.Job == "" {
		return
	}
	changed := false
	if s.State == "restarting" {
		if update.Newer(version, s.From) || strings.TrimPrefix(version, "v") == strings.TrimPrefix(s.To, "v") {
			s.State, s.Msg, s.RebootNeeded = "updated", fmt.Sprintf("updated %s → %s", s.From, version), true
		} else {
			s.State, s.Msg = "failed", fmt.Sprintf("the new version didn't start; still running %s", version)
		}
		s.Boot, changed = bootID(), true
	}
	if s.Boot != "" && s.Boot != bootID() {
		if s.State == "rebooting" || s.RebootNeeded {
			s.State, s.Msg = "rebooted", "rebooted "+time.Now().Format("2006-01-02 15:04")
		}
		s.RebootNeeded, s.Boot, changed = false, bootID(), true
	}
	if changed {
		saveUpdateState(s)
	}
}

// addUpdateReport puts the update state and capabilities into a check-in report.
func addUpdateReport(rep *Report) {
	if !remoteCapable() {
		return
	}
	rep.Caps = []string{"update", "reboot"}
	s := loadUpdateState()
	state := s.State
	if state == "restarting" || state == "rebooted" {
		state = map[string]string{"restarting": "working", "rebooted": "updated"}[state]
	}
	rep.UpdateJob, rep.UpdateState, rep.UpdateMsg, rep.RebootNeeded = s.Job, state, s.Msg, s.RebootNeeded
}

// runRemoteCmd carries out a verified command from the server. It may
// restart this program (update) or the computer (reboot).
func (a *Agent) runRemoteCmd(cmdJSON string, c Config) {
	var cmd remoteCmd
	if err := json.Unmarshal([]byte(cmdJSON), &cmd); err != nil || cmd.ID == "" {
		return
	}
	prev := loadUpdateState()
	if prev.Job == cmd.ID {
		return // already handled
	}
	fail := func(msg string) {
		log.Printf("remote %s %s failed: %s", cmd.Kind, cmd.ID, msg)
		saveUpdateState(updateState{Job: cmd.ID, State: "failed", Msg: msg, RebootNeeded: prev.RebootNeeded})
		a.checkinSoon()
	}
	switch cmd.Kind {
	case "reboot":
		log.Printf("remote reboot %s: the time server asked this computer to reboot", cmd.ID)
		saveUpdateState(updateState{Job: cmd.ID, State: "rebooting", Msg: "rebooting (asked by the time server)", RebootNeeded: prev.RebootNeeded})
		rep := newReport("system", true, nil, time.Time{}, "")
		addUpdateReport(rep)
		_, _ = checkin(&c, rep) // tell the server before going down
		if err := rebootComputer(); err != nil {
			fail("reboot failed: " + err.Error())
		}
	case "update":
		saveUpdateState(updateState{Job: cmd.ID, State: "working", Msg: "checking the computer login", RebootNeeded: prev.RebootNeeded})
		a.checkinSoon()
		if err := a.doUpdate(cmd, c); err != nil {
			fail(err.Error())
		}
	}
}

func (a *Agent) doUpdate(cmd remoteCmd, c Config) error {
	if c.Key == nil || cmd.Creds == nil {
		return errors.New("no login received")
	}
	plain, err := keys.OpenWithKey(c.Key.raw(), c.ID, *cmd.Creds)
	if err != nil {
		return errors.New("couldn't open the login sent by the server")
	}
	var cr struct{ Username, Password string }
	_ = json.Unmarshal(plain, &cr)
	err = checkComputerLogin(cr.Username, cr.Password)
	cr.Password = ""
	if err != nil {
		return fmt.Errorf("computer login rejected for %q: %v", cr.Username, err)
	}
	if !update.Newer(cmd.Version, version) {
		return fmt.Errorf("already running %s", version)
	}

	saveUpdateState(updateState{Job: cmd.ID, State: "working", Msg: "downloading " + cmd.Version, To: cmd.Version, From: version})
	dl := filepath.Join(systemDir(), "update-download.advntp")
	defer os.Remove(dl)
	if err := downloadUpdate(c, cmd, dl); err != nil {
		return fmt.Errorf("download failed: %v", err)
	}
	dir := filepath.Join(systemDir(), "update-new")
	_ = os.RemoveAll(dir)
	defer os.RemoveAll(dir)
	m, err := update.OpenProduct(dl, dir, update.ClientProduct) // checks the release signature
	if err != nil {
		return err
	}
	if m.Version != cmd.Version {
		return fmt.Errorf("server sent %s, expected %s", m.Version, cmd.Version)
	}
	name := progName + "-" + runtime.GOOS + "-" + runtime.GOARCH // advntp-client-… or advntp-relay-…
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	newBin := filepath.Join(dir, name)
	if _, err := os.Stat(newBin); err != nil {
		return fmt.Errorf("the update has no program for this computer (%s/%s)", runtime.GOOS, runtime.GOARCH)
	}
	out, err := exec.Command(newBin, "version").CombinedOutput()
	if err != nil || !strings.Contains(string(out), strings.TrimPrefix(m.Version, "v")) {
		return fmt.Errorf("the new program failed its test run: %s", strings.TrimSpace(string(out)))
	}

	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	if err := replaceProgram(exe, newBin); err != nil {
		return fmt.Errorf("installing failed: %v", err)
	}
	saveUpdateState(updateState{Job: cmd.ID, State: "restarting", Msg: "installed " + m.Version + ", restarting", To: m.Version, From: version})
	log.Printf("remote update %s: installed %s over %s, restarting", cmd.ID, m.Version, version)
	return restartService()
}

// downloadUpdate fetches the client update file (signed request) and checks size + SHA-256.
func downloadUpdate(c Config, cmd remoteCmd, path string) error {
	ts := time.Now().Unix()
	nonce := hex.EncodeToString(keys.Random(16))
	q := map[string]any{"id": c.ID, "key_id": c.Key.ID, "ts": ts, "nonce": nonce, "job": cmd.ID,
		"sig": keys.Sign(c.Key.raw(), "update-file", c.ID, strconv.FormatUint(uint64(c.Key.ID), 10), strconv.FormatInt(ts, 10), nonce, cmd.ID)}
	b, _ := json.Marshal(q)
	hc := httpClient(&c)
	hc.Timeout = 15 * time.Minute
	resp, err := hc.Post(c.Server+"/api/device/update-file", "application/json", bytes.NewReader(b))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var e struct{ Error string }
		_ = json.NewDecoder(resp.Body).Decode(&e)
		return fmt.Errorf("server said %d %s", resp.StatusCode, e.Error)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, update.MaxSize+1))
	f.Close()
	if err != nil {
		return err
	}
	if (cmd.Size > 0 && n != cmd.Size) || (cmd.SHA256 != "" && hex.EncodeToString(h.Sum(nil)) != cmd.SHA256) {
		return errors.New("the file arrived damaged")
	}
	return nil
}

// checkinSoon makes the agent check in (and so report progress) right away.
func (a *Agent) checkinSoon() {
	a.mu.Lock()
	a.lastCheckin = time.Time{}
	a.mu.Unlock()
	select {
	case a.wake <- struct{}{}:
	default:
	}
}
