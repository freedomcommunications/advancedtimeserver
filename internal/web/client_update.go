package web

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/you/advntp/internal/keys"
	"github.com/you/advntp/internal/store"
	"github.com/you/advntp/internal/update"
)

// Client updates and reboots, pushed from the server.
//
//  1. The admin uploads a signed client update (advntp-client-update-vX.advntp).
//     The server checks the signature and keeps it in <data>/client-update/.
//  2. The admin ticks clients and clicks Update, typing the client computers'
//     login (an administrator account on those machines). Each client gets a
//     job, kept only in memory: the login is never written to disk.
//  3. At its next check-in (≤ 1 minute) the client receives the job in the
//     signed reply, with the login encrypted under that client's own key.
//  4. The client checks the login against its own operating system, downloads
//     the file, checks the release signature itself, installs it, restarts,
//     and reports the result in its check-ins ("updated, reboot needed" / "failed").
//  5. The admin clicks Reboot; the client gets a signed reboot job and reboots.
//
// Only clients installed as the system time client on Linux or Windows take
// jobs (they report caps "update" and "reboot").

const (
	jobSentTimeout   = 20 * time.Minute // no result after this: give up
	jobQueuedTimeout = 2 * time.Hour    // never picked up (client offline): drop it and its login
)

type clientJob struct {
	ID       string    `json:"id"`
	Kind     string    `json:"kind"` // update | reboot
	Version  string    `json:"version,omitempty"`
	By       string    `json:"by"`
	Created  time.Time `json:"created"`
	Sent     time.Time `json:"sent"`
	username string
	password string
}

type ClientUpdateInfo struct {
	Version   string    `json:"version"`
	Notes     string    `json:"notes"`
	Platforms []string  `json:"platforms"` // e.g. linux/amd64, windows/arm64
	SHA256    string    `json:"sha256"`
	Size      int64     `json:"size"`
	By        string    `json:"by"`
	At        time.Time `json:"at"`
}

func clientUpdateDir() string  { return filepath.Join(DataDir, "client-update") }
func clientUpdateFile() string { return filepath.Join(clientUpdateDir(), "client.advntp") }

func readClientUpdateInfo() *ClientUpdateInfo {
	b, err := os.ReadFile(filepath.Join(clientUpdateDir(), "info.json"))
	if err != nil {
		return nil
	}
	var i ClientUpdateInfo
	if json.Unmarshal(b, &i) != nil {
		return nil
	}
	if _, err := os.Stat(clientUpdateFile()); err != nil {
		return nil
	}
	return &i
}

// platformOf turns "advntp-client-linux-arm64" / "advntp-client-windows-amd64.exe" into "linux/arm64".
func platformOf(name string) string {
	n := strings.TrimSuffix(strings.TrimPrefix(name, "advntp-client-"), ".exe")
	i := strings.LastIndex(n, "-")
	if i < 0 {
		return ""
	}
	return n[:i] + "/" + n[i+1:]
}

func (w *Web) apiClientUpdateUpload(rw http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(rw, r.Body, update.MaxSize+1<<20)
	f, _, err := r.FormFile("file")
	if err != nil {
		errJSON(rw, 400, "no file received (max 200 MB)")
		return
	}
	defer f.Close()
	if err := os.MkdirAll(clientUpdateDir(), 0o700); err != nil {
		errJSON(rw, 500, err.Error())
		return
	}
	tmp := filepath.Join(clientUpdateDir(), "upload.tmp")
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		errJSON(rw, 500, err.Error())
		return
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), f)
	out.Close()
	if err != nil {
		os.Remove(tmp)
		errJSON(rw, 400, "upload failed: "+err.Error())
		return
	}
	m, err := update.OpenProduct(tmp, "", update.ClientProduct)
	var plats []string
	if err == nil {
		for name := range m.Files {
			if p := platformOf(name); strings.HasPrefix(p, "linux/") || strings.HasPrefix(p, "windows/") || strings.HasPrefix(p, "darwin/") {
				plats = append(plats, p)
			}
		}
		if len(plats) == 0 {
			err = errors.New("the file has no Linux, Windows or Mac client programs")
		}
	}
	if err != nil {
		os.Remove(tmp)
		log.Printf("client update: %s uploaded a rejected file: %v", currentUser(r), err)
		errJSON(rw, 400, err.Error())
		return
	}
	sort.Strings(plats)
	if err := os.Rename(tmp, clientUpdateFile()); err != nil {
		errJSON(rw, 500, err.Error())
		return
	}
	info := ClientUpdateInfo{Version: m.Version, Notes: m.Notes, Platforms: plats, SHA256: hex.EncodeToString(h.Sum(nil)),
		Size: n, By: currentUser(r), At: time.Now()}
	b, _ := json.MarshalIndent(info, "", "  ")
	_ = os.WriteFile(filepath.Join(clientUpdateDir(), "info.json"), b, 0o600)
	// queued update jobs for an older file now point at this one
	w.mu.Lock()
	for _, j := range w.jobs {
		if j.Kind == "update" && j.Sent.IsZero() {
			j.Version = m.Version
		}
	}
	w.mu.Unlock()
	log.Printf("client update: %s uploaded client %s (signature OK)", currentUser(r), m.Version)
	writeJSON(rw, 200, map[string]any{"ok": true, "info": info})
}

// ---------- jobs ----------

type pushReq struct {
	IDs      []string `json:"ids"`
	Username string   `json:"username"`
	Password string   `json:"password"`
}

func (w *Web) apiClientUpdatePush(rw http.ResponseWriter, r *http.Request) {
	var q pushReq
	if err := readJSON(r, &q); err != nil {
		errJSON(rw, 400, "bad request")
		return
	}
	info := readClientUpdateInfo()
	if info == nil {
		errJSON(rw, 400, "upload a client update file first (Settings → Updates → Client updates)")
		return
	}
	q.Username = strings.TrimSpace(q.Username)
	if q.Username == "" || q.Password == "" || len(q.Username) > 128 || len(q.Password) > 256 {
		errJSON(rw, 400, "type the client computers' username and password")
		return
	}
	queued, skipped := w.queueJobs(q.IDs, "update", info.Version, currentUser(r), q.Username, q.Password)
	log.Printf("client update: %s queued %s for %d client(s)", currentUser(r), info.Version, queued)
	writeJSON(rw, 200, map[string]any{"queued": queued, "skipped": skipped})
}

func (w *Web) apiClientReboot(rw http.ResponseWriter, r *http.Request) {
	var q struct {
		IDs []string `json:"ids"`
	}
	if err := readJSON(r, &q); err != nil {
		errJSON(rw, 400, "bad request")
		return
	}
	queued, skipped := w.queueJobs(q.IDs, "reboot", "", currentUser(r), "", "")
	log.Printf("client reboot: %s queued a reboot for %d client(s)", currentUser(r), queued)
	writeJSON(rw, 200, map[string]any{"queued": queued, "skipped": skipped})
}

func (w *Web) apiClientJobCancel(rw http.ResponseWriter, r *http.Request) {
	var q struct {
		IDs []string `json:"ids"`
	}
	if err := readJSON(r, &q); err != nil {
		errJSON(rw, 400, "bad request")
		return
	}
	n := 0
	w.mu.Lock()
	for _, id := range q.IDs {
		if j, ok := w.jobs[id]; ok && j.Sent.IsZero() {
			delete(w.jobs, id)
			n++
		}
	}
	w.mu.Unlock()
	writeJSON(rw, 200, map[string]any{"cancelled": n})
}

// queueJobs adds a job for every listed client that can take it.
// skipped maps client name → reason.
func (w *Web) queueJobs(ids []string, kind, version, by, user, pass string) (int, map[string]string) {
	skipped := map[string]string{}
	queued := 0
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, id := range ids {
		c, ok := w.st.Get(id)
		if !ok {
			continue
		}
		switch {
		case c.Status != store.Approved || c.Manual:
			skipped[c.Name] = "not an app client"
		case !c.Report.HasCap(kind):
			skipped[c.Name] = "isn't installed as the system time client on Linux or Windows with version 1.0.2 or later — update it by hand once"
		case kind == "update" && c.Report.Version != "" && !update.Newer(version, c.Report.Version):
			skipped[c.Name] = "already runs " + c.Report.Version
		case w.jobs[id] != nil && !w.jobs[id].Sent.IsZero():
			skipped[c.Name] = "is busy with a " + w.jobs[id].Kind
		default:
			w.jobs[id] = &clientJob{ID: hex.EncodeToString(keys.Random(8)), Kind: kind, Version: version, By: by,
				Created: time.Now(), username: user, password: pass}
			queued++
		}
	}
	return queued, skipped
}

// expireJobs drops jobs that went nowhere. Caller holds w.mu.
func (w *Web) expireJobs() {
	for id, j := range w.jobs {
		if (!j.Sent.IsZero() && time.Since(j.Sent) > jobSentTimeout) || (j.Sent.IsZero() && time.Since(j.Created) > jobQueuedTimeout) {
			delete(w.jobs, id)
		}
	}
}

// jobViews: per client id, its open job (for the admin page). Never includes the login.
func (w *Web) jobViews() map[string]clientJob {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.expireJobs()
	out := map[string]clientJob{}
	for id, j := range w.jobs {
		out[id] = *j
	}
	return out
}

// jobForCheckin is called by a check-in of client id that reported rep. It
// returns the signed command for the reply, if there is one, and closes jobs
// the client has reported a result for.
func (w *Web) jobForCheckin(id, nonce string, raw []byte, rep *store.Report) (cmd, sig string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.expireJobs()
	j := w.jobs[id]
	if j == nil {
		return "", ""
	}
	if !j.Sent.IsZero() {
		// result reported: the job is done
		if rep != nil && rep.UpdateJob == j.ID && rep.UpdateState != "" && rep.UpdateState != "working" {
			delete(w.jobs, id)
		}
		return "", ""
	}
	if rep == nil || !rep.HasCap(j.Kind) {
		return "", ""
	}
	c := map[string]any{"id": j.ID, "kind": j.Kind}
	if j.Kind == "update" {
		info := readClientUpdateInfo()
		if info == nil {
			delete(w.jobs, id)
			return "", ""
		}
		creds, _ := json.Marshal(map[string]string{"username": j.username, "password": j.password})
		sealed, err := keys.SealWithKey(raw, id, creds)
		if err != nil {
			return "", ""
		}
		c["version"], c["sha256"], c["size"], c["creds"] = info.Version, info.SHA256, info.Size, sealed
	}
	b, _ := json.Marshal(c)
	j.Sent, j.password = time.Now(), "" // the login is gone from the server once handed over
	log.Printf("device API: sent %s job %s to %s", j.Kind, j.ID, id)
	return string(b), keys.Sign(raw, "checkin-cmd", id, nonce, string(b))
}

// apiDeviceUpdateFile streams the client update to a client that has a
// current update job, after checking its signed request.
func (w *Web) apiDeviceUpdateFile(rw http.ResponseWriter, r *http.Request) {
	var q struct {
		ID    string `json:"id"`
		KeyID uint32 `json:"key_id"`
		TS    int64  `json:"ts"`
		Nonce string `json:"nonce"`
		Job   string `json:"job"`
		Sig   string `json:"sig"`
	}
	if err := readJSON(r, &q); err != nil {
		errJSON(rw, 400, "bad request")
		return
	}
	if d := time.Since(time.Unix(q.TS, 0)); d > keys.CheckinMaxSkew || d < -keys.CheckinMaxSkew {
		errJSON(rw, 400, "timestamp too far off")
		return
	}
	raw, _, blocked, err := w.st.CheckinKey(q.ID, q.KeyID)
	if err != nil || blocked || !keys.VerifySig(raw, q.Sig, "update-file", q.ID, strconv.FormatUint(uint64(q.KeyID), 10), strconv.FormatInt(q.TS, 10), q.Nonce, q.Job) {
		errJSON(rw, 401, "not allowed")
		return
	}
	if !w.useNonce(q.ID + "|" + q.Nonce) {
		errJSON(rw, 401, "replayed request")
		return
	}
	w.mu.Lock()
	j := w.jobs[q.ID]
	ok := j != nil && j.ID == q.Job && j.Kind == "update" && !j.Sent.IsZero()
	w.mu.Unlock()
	if !ok {
		errJSON(rw, 404, "no update job for this client")
		return
	}
	f, err := os.Open(clientUpdateFile())
	if err != nil {
		errJSON(rw, 404, "no client update on the server")
		return
	}
	defer f.Close()
	st, _ := f.Stat()
	rw.Header().Set("Content-Type", "application/octet-stream")
	rw.Header().Set("Content-Length", fmt.Sprint(st.Size()))
	_, _ = io.Copy(rw, f)
}
