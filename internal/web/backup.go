package web

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/you/advntp/internal/store"
)

// Backups: one encrypted file holding everything needed to bring the server
// back on new hardware — settings, admin logins, master keys, clients (so
// their keys keep working), alerts, offset history and the HTTPS certificate
// (so clients, which pin it, still trust the server).
//
// File format: "ADVNTP-BACKUP" 0x01 | salt(16) | nonce(12) | AES-256-GCM
// ciphertext of a JSON bundle; the key is PBKDF2-SHA256(password, salt, 600k).
// The header bytes are authenticated too.

const backupMagic = "ADVNTP-BACKUP\x01"

// backupFiles are the files (in the data folder) a backup carries.
var backupFiles = []string{"state.json", "cert.pem", "key.pem", "history.json"}

type backupBundle struct {
	Format  int               `json:"format"`
	Created time.Time         `json:"created"`
	Server  string            `json:"server"`  // server name
	Version string            `json:"version"` // advntpd version that made it
	Files   map[string][]byte `json:"files"`
}

func backupKey(pw string, salt []byte) []byte {
	k, _ := pbkdf2.Key(sha256.New, pw, salt, 600_000, 32)
	return k
}

func sealBackup(b backupBundle, pw string) ([]byte, error) {
	plain, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	nonce := make([]byte, 12)
	_, _ = rand.Read(salt)
	_, _ = rand.Read(nonce)
	blk, _ := aes.NewCipher(backupKey(pw, salt))
	gcm, _ := cipher.NewGCM(blk)
	head := append(append([]byte(backupMagic), salt...), nonce...)
	return gcm.Seal(head, nonce, plain, head), nil
}

func openBackup(data []byte, pw string) (*backupBundle, error) {
	n := len(backupMagic)
	if len(data) < n+16+12+16 || string(data[:n]) != backupMagic {
		return nil, errors.New("this is not an Advanced Time Server backup file")
	}
	head := data[:n+28]
	salt, nonce := data[n:n+16], data[n+16:n+28]
	blk, _ := aes.NewCipher(backupKey(pw, salt))
	gcm, _ := cipher.NewGCM(blk)
	plain, err := gcm.Open(nil, nonce, data[n+28:], head)
	if err != nil {
		return nil, errors.New("wrong backup password (or the file is damaged)")
	}
	var b backupBundle
	if err := json.Unmarshal(plain, &b); err != nil || b.Files["state.json"] == nil {
		return nil, errors.New("the backup file is damaged")
	}
	return &b, nil
}

// apiBackup: POST {password} → the encrypted backup file.
func (w *Web) apiBackup(rw http.ResponseWriter, r *http.Request) {
	var q struct{ Password string }
	if err := readJSON(r, &q); err != nil {
		errJSON(rw, 400, "bad request")
		return
	}
	if len(q.Password) < 10 {
		errJSON(rw, 400, "choose a backup password of at least 10 characters — it protects every key in the file")
		return
	}
	snap, err := w.st.Snapshot()
	if err != nil {
		errJSON(rw, 500, err.Error())
		return
	}
	w.hist.save() // so the backup has the latest graphs
	b := backupBundle{Format: 1, Created: time.Now().UTC(), Server: w.st.Settings().ServerName, Version: Version,
		Files: map[string][]byte{"state.json": snap}}
	for _, f := range backupFiles[1:] {
		if data, err := os.ReadFile(filepath.Join(DataDir, f)); err == nil {
			b.Files[f] = data
		}
	}
	out, err := sealBackup(b, q.Password)
	if err != nil {
		errJSON(rw, 500, err.Error())
		return
	}
	log.Printf("backup: %s downloaded a backup", currentUser(r))
	name := "advntp-backup-" + time.Now().Format("2006-01-02") + ".advntp-backup"
	rw.Header().Set("Content-Type", "application/octet-stream")
	rw.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	rw.Header().Set("Content-Length", strconv.Itoa(len(out)))
	rw.Header().Set("Cache-Control", "no-store")
	_, _ = rw.Write(out)
}

// apiRestore: multipart file + password. With check=1 it only reports what
// the backup holds; otherwise it replaces this server's data with the
// backup's and restarts the server (systemd starts it again).
func (w *Web) apiRestore(rw http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(rw, r.Body, 64<<20)
	f, _, err := r.FormFile("file")
	if err != nil {
		errJSON(rw, 400, "no backup file received")
		return
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		errJSON(rw, 400, "upload failed")
		return
	}
	b, err := openBackup(data, r.FormValue("password"))
	if err != nil {
		errJSON(rw, 400, err.Error())
		return
	}
	clients, users, err := store.BackupSummary(b.Files["state.json"])
	if err != nil {
		errJSON(rw, 400, err.Error())
		return
	}
	info := map[string]any{"created": b.Created, "server": b.Server, "version": b.Version,
		"clients": clients, "users": users, "certificate": b.Files["cert.pem"] != nil}
	if r.FormValue("check") == "1" {
		writeJSON(rw, 200, info)
		return
	}
	if s := ReadUpdateStatus(); (s.State == "queued" || s.State == "applying") && time.Since(s.At) < 2*time.Minute {
		errJSON(rw, 409, "an update is being applied — try again in a minute")
		return
	}
	// The running server must not write its old state over the restored one.
	w.st.Freeze()
	w.hist.freeze()
	for _, name := range backupFiles {
		data, ok := b.Files[name]
		if !ok {
			continue
		}
		perm := os.FileMode(0o600)
		if name == "cert.pem" {
			perm = 0o644
		}
		if err := WriteFileNoFollow(DataDir, name, data, perm); err != nil {
			errJSON(rw, 500, "restore failed while writing "+name+": "+err.Error()+" — restart the server (sudo systemctl restart advntpd) before trying again")
			return
		}
	}
	log.Printf("backup: %s restored a backup from %s (%d clients) — restarting", currentUser(r), b.Created.Format(time.RFC3339), clients)
	info["ok"] = true
	writeJSON(rw, 200, info)
	if fl, ok := rw.(http.Flusher); ok {
		fl.Flush()
	}
	go func() {
		time.Sleep(time.Second)
		os.Exit(3) // systemd (Restart=on-failure) starts the restored server
	}()
}
