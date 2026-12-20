package web

import (
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/you/advntp/internal/keys"
	"github.com/you/advntp/internal/store"
)

// Device API. Every answer about a registration is one of:
//
//	pending   – waiting for the admin to approve it
//	blocked   – refused, blocked or removed by the admin
//	approved  – registration successful; the key is delivered sealed to the device
//
// Keys only ever travel encrypted to the one device that owns them.

func apiStatus(s store.Status) string {
	switch s {
	case store.Approved:
		return "approved"
	case store.Pending:
		return "pending"
	}
	return "blocked"
}

type deviceRegisterReq struct {
	Username  string   `json:"username"`
	Password  string   `json:"password"`
	Name      string   `json:"name"`
	Hostname  string   `json:"hostname"`
	OS        string   `json:"os"`
	DevicePub string   `json:"device_pub"` // one-time X25519 public key
	MACs      []string `json:"macs"`       // hardware addresses (blocked devices can't come back)
}

func (w *Web) apiDeviceRegister(rw http.ResponseWriter, r *http.Request) {
	settings := w.st.Settings()
	if !settings.AllowRegistration {
		errJSON(rw, 403, "registration is turned off on this server")
		return
	}
	var q deviceRegisterReq
	if err := readJSON(r, &q); err != nil {
		errJSON(rw, 400, "bad request")
		return
	}
	ip := clientIP(r)
	if w.loginLocked(ip) {
		errJSON(rw, 429, "too many failed logins, try again in 10 minutes")
		return
	}
	// any admin or installer account may register devices
	if _, ok := w.st.CheckLogin(q.Username, q.Password); !ok {
		w.loginFailed(ip)
		log.Printf("device API: registration with wrong login from %s", ip)
		errJSON(rw, 401, "wrong admin username or password")
		return
	}
	if mac, blocked := w.st.IsBlockedMAC(q.MACs); blocked {
		log.Printf("device API: refused registration from blocked MAC %s (%s)", mac, ip)
		writeJSON(rw, 200, map[string]any{"status": "blocked", "error": "registration blocked: this device was blocked by the server admin"})
		return
	}
	if !keys.ValidPublic(q.DevicePub) {
		errJSON(rw, 400, "this client is too old — update it")
		return
	}
	if w.st.PendingCount() >= 200 {
		errJSON(rw, 429, "too many pending requests")
		return
	}
	name := clean(q.Name, 64)
	if name == "" {
		name = clean(q.Hostname, 64)
	}
	c, err := w.st.Register(name, clean(q.Hostname, 128), clean(q.OS, 32), ip, q.DevicePub, q.MACs)
	if err != nil {
		errJSON(rw, 500, err.Error())
		return
	}
	log.Printf("device API: registration %s (%s) from %s by %s — pending approval", c.ID, c.Name, ip, q.Username)
	if settings.AutoApproveAdmin {
		if c, err = w.st.Approve(c.ID); err == nil {
			log.Printf("device API: auto-approved %s (%s)", c.ID, c.Name)
		}
	}
	writeJSON(rw, 200, map[string]any{"id": c.ID, "status": apiStatus(c.Status)})
}

// apiDeviceStatus answers pending / blocked / approved. While the device has
// not yet used its key, an approved answer carries the key sealed to the
// device's one-time public key, so only that device can open it.
func (w *Web) apiDeviceStatus(rw http.ResponseWriter, r *http.Request) {
	var q struct {
		ID string `json:"id"`
	}
	if err := readJSON(r, &q); err != nil {
		errJSON(rw, 400, "bad request")
		return
	}
	c, ok := w.st.Get(q.ID)
	if !ok {
		writeJSON(rw, 200, map[string]any{"status": "blocked"})
		return
	}
	out := map[string]any{"status": apiStatus(c.Status)}
	if c.Status == store.Approved && c.DevicePub != "" {
		mat, err := w.st.Material(c.ID, w.ntpPort)
		if err == nil {
			plain, _ := json.Marshal(mat)
			if sealed, err := keys.SealToDevice(c.DevicePub, c.ID, plain); err == nil {
				out["key"] = sealed
			}
		}
	}
	writeJSON(rw, 200, out)
}

type checkinReq struct {
	ID     string        `json:"id"`
	KeyID  uint32        `json:"key_id"`
	TS     int64         `json:"ts"`
	Nonce  string        `json:"nonce"`
	Sig    string        `json:"sig"`
	Report *store.Report `json:"report"` // health: offset, last sync, mode…
	MACs   []string      `json:"macs"`
}

// checkinParts is what a check-in signature covers.
func checkinParts(q checkinReq) []string {
	return []string{"checkin", q.ID, strconv.FormatUint(uint64(q.KeyID), 10), strconv.FormatInt(q.TS, 10), q.Nonce}
}

// apiDeviceCheckin: the device proves it holds its key (HMAC over a fresh
// timestamp + nonce). If the admin issued it a new key, the new key comes
// back encrypted under the key it just proved. The reply is signed too.
func (w *Web) apiDeviceCheckin(rw http.ResponseWriter, r *http.Request) {
	var q checkinReq
	if err := readJSON(r, &q); err != nil {
		errJSON(rw, 400, "bad request")
		return
	}
	if d := time.Since(time.Unix(q.TS, 0)); d > keys.CheckinMaxSkew || d < -keys.CheckinMaxSkew {
		errJSON(rw, 400, "check-in timestamp too far off (is this computer's clock badly wrong?)")
		return
	}
	if n, err := hex.DecodeString(q.Nonce); err != nil || len(n) < 16 {
		errJSON(rw, 400, "bad nonce")
		return
	}
	raw, isOld, blocked, err := w.st.CheckinKey(q.ID, q.KeyID)
	if err != nil {
		// unknown device or key: nothing to sign with
		writeJSON(rw, 200, map[string]any{"status": "blocked", "signed": false})
		return
	}
	if !keys.VerifySig(raw, q.Sig, checkinParts(q)...) {
		writeJSON(rw, 401, map[string]any{"error": "bad signature"})
		return
	}
	if !w.useNonce(q.ID + "|" + q.Nonce) {
		writeJSON(rw, 401, map[string]any{"error": "replayed check-in"})
		return
	}
	if q.Report != nil && !blocked {
		rep := *q.Report
		rep.Version, rep.OS, rep.Hostname, rep.Mode = clean(rep.Version, 32), clean(rep.OS, 32), clean(rep.Hostname, 128), clean(rep.Mode, 16)
		rep.Error = clean(rep.Error, 300)
		rep.UpdateJob, rep.UpdateState, rep.UpdateMsg = clean(rep.UpdateJob, 32), clean(rep.UpdateState, 16), clean(rep.UpdateMsg, 300)
		var caps []string
		for _, c := range rep.Caps {
			if c == "update" || c == "reboot" {
				caps = append(caps, c)
			}
		}
		rep.Caps = caps
		if r := rep.Relay; r != nil {
			if rep.Mode != "relay" {
				rep.Relay = nil
			} else {
				r.Error = clean(r.Error, 200)
				for _, l := range []*[]string{&r.Networks, &r.Served} {
					if len(*l) > 16 {
						*l = (*l)[:16]
					}
					for i := range *l {
						(*l)[i] = clean((*l)[i], 64)
					}
				}
			}
		}
		*q.Report = rep
		w.st.SetReport(q.ID, rep)
		if !rep.LastSync.IsZero() && rep.Mode != "cli" {
			w.hist.add(q.ID, rep.LastSync, rep.OffsetMs, rep.Synced)
		}
		w.st.SetMACs(q.ID, q.MACs)
	}
	status := "approved"
	var rekey *keys.Sealed
	switch {
	case blocked:
		status = "blocked"
	case isOld:
		// device is still on its old key: hand over the new one, sealed under the old
		if mat, err := w.st.Material(q.ID, w.ntpPort); err == nil {
			plain, _ := json.Marshal(mat)
			if s, err := keys.SealWithKey(raw, q.ID, plain); err == nil {
				rekey = &s
				log.Printf("device API: delivering new key %d to %s", mat.KeyID, q.ID)
			}
		}
	default:
		w.st.KeyUsed(q.ID, q.KeyID)
	}
	rekeyData := ""
	if rekey != nil {
		rekeyData = rekey.Data
	}
	out := map[string]any{
		"status": status, "signed": true,
		"sig": keys.Sign(raw, "checkin-reply", q.ID, q.Nonce, status, rekeyData),
	}
	if status == "approved" {
		// display preferences for the client computer, signed separately so older clients ignore them
		p := struct {
			Clock     string   `json:"clock"`
			RelayNets []string `json:"relay_nets,omitempty"` // relays: networks to serve (none = all)
		}{}
		if w.st.Settings().ClientClock24h {
			p.Clock = "24h"
		}
		if c, ok := w.st.Get(q.ID); ok {
			p.RelayNets = c.RelayNets
		}
		b, _ := json.Marshal(p)
		prefs := string(b)
		out["prefs"], out["prefs_sig"] = prefs, keys.Sign(raw, "checkin-prefs", q.ID, q.Nonce, prefs)
	}
	if rekey != nil {
		out["rekey"] = rekey
	} else if status == "approved" {
		// a pushed update or reboot, signed separately so older clients ignore it
		if cmd, sig := w.jobForCheckin(q.ID, q.Nonce, raw, q.Report); cmd != "" {
			out["cmd"], out["cmd_sig"] = cmd, sig
		}
	}
	writeJSON(rw, 200, out)
}

// useNonce returns false if the nonce was already used in the replay window.
func (w *Web) useNonce(n string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	if len(w.nonces) > 10000 {
		for k, t := range w.nonces {
			if now.Sub(t) > 2*keys.CheckinMaxSkew {
				delete(w.nonces, k)
			}
		}
	}
	if _, seen := w.nonces[n]; seen {
		return false
	}
	w.nonces[n] = now
	return true
}
