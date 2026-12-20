package web

import (
	"encoding/hex"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/you/advntp/internal/ntp"
	"github.com/you/advntp/internal/store"
)

// ---------- views (never contain key material) ----------

type keyView struct {
	KeyID  uint32      `json:"key_id"`
	Type   ntp.KeyType `json:"type"`
	Master int         `json:"master"`
	Issued time.Time   `json:"issued"`
	Legacy bool        `json:"legacy"`
}

func slotView(k *store.KeySlot) *keyView {
	if k == nil {
		return nil
	}
	return &keyView{KeyID: k.KeyID, Type: k.Type, Master: k.Master, Issued: k.Issued, Legacy: k.Master == 0}
}

type clientView struct {
	ID         string        `json:"id"`
	Name       string        `json:"name"`
	Hostname   string        `json:"hostname"`
	OS         string        `json:"os"`
	Notes      string        `json:"notes"`
	Status     string        `json:"status"`
	Manual     bool          `json:"manual"`
	RequestIP  string        `json:"request_ip"`
	CreatedAt  time.Time     `json:"created_at"`
	ApprovedAt time.Time     `json:"approved_at"`
	LastSeen   time.Time     `json:"last_seen"`
	LastIP     string        `json:"last_ip"`
	Requests   uint64        `json:"requests"`
	Key        *keyView      `json:"key,omitempty"`
	OldKey     *keyView      `json:"old_key,omitempty"`
	Delivered  bool          `json:"delivered"` // device has used its current key
	OldClient  bool          `json:"old_client"`
	MACs       []string      `json:"macs"`
	Report     *store.Report `json:"report,omitempty"`
	Alive      bool          `json:"alive"` // heard from in the last 3 minutes
	LastHeard  time.Time     `json:"last_heard"`
	RelayNets  []string      `json:"relay_nets,omitempty"` // relays: networks chosen to serve (none = all)
}

// aliveWindow: app devices check in every minute; three missed check-ins = offline.
const aliveWindow = 3 * time.Minute

func viewOf(c store.Client) clientView {
	heard := c.LastSeen
	if c.Report != nil && c.Report.At.After(heard) {
		heard = c.Report.At
	}
	if c.MACs == nil {
		c.MACs = []string{}
	}
	return clientView{
		MACs: c.MACs, Report: c.Report, LastHeard: heard,
		Alive: c.Status == store.Approved && !heard.IsZero() && time.Since(heard) < aliveWindow,
		ID:    c.ID, Name: c.Name, Hostname: c.Hostname, OS: c.OS, Notes: c.Notes, Status: apiStatus(c.Status),
		Manual: c.Manual, RequestIP: c.RequestIP, CreatedAt: c.CreatedAt, ApprovedAt: c.ApprovedAt,
		LastSeen: c.LastSeen, LastIP: c.LastIP, Requests: c.Requests,
		Key: slotView(c.Key), OldKey: slotView(c.OldKey), Delivered: c.Delivered,
		OldClient: c.Status == store.Pending && c.DevicePub == "" && !c.Manual,
		RelayNets: c.RelayNets,
	}
}

func (w *Web) apiOverview(rw http.ResponseWriter, r *http.Request) {
	cs := w.st.Clients()
	views := make([]clientView, len(cs))
	for i, c := range cs {
		views[i] = viewOf(c)
	}
	writeJSON(rw, 200, map[string]any{
		"status":        w.clock.Status(),
		"stats":         w.ntp.Stats(),
		"clients":       views,
		"masters":       w.st.Masters(),
		"rejected":      w.ntp.RejectedList(),
		"settings":      w.st.Settings(),
		"uptime_s":      int(time.Since(w.started).Seconds()),
		"ntp_port":      w.ntpPort,
		"version":       Version,
		"users":         w.st.Users(),
		"me":            currentUser(r),
		"blocked_macs":  w.st.BlockedMACs(),
		"update":        w.updateStatus(),
		"client_update": readClientUpdateInfo(),
		"jobs":          w.jobViews(),
		"server_now_ms": float64(w.clock.Now().UnixNano()) / 1e6,
	})
}

// manualKeyInfo returns a manual device's current key for copying into its
// NTP config (chrony etc.). App devices' keys are never shown: only the
// device holds them.
func (w *Web) manualKeyInfo(id string) (map[string]any, error) {
	c, ok := w.st.Get(id)
	if !ok || !c.Manual {
		return nil, errNotManual
	}
	mat, err := w.st.Material(id, w.ntpPort)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"client":     viewOf(c),
		"key_id":     mat.KeyID,
		"key_type":   mat.KeyType,
		"key_hex":    hex.EncodeToString(mat.Key),
		"chrony_key": store.ChronyKeyLine(mat.KeyID, mat.KeyType, mat.Key),
	}, nil
}

type webErr string

func (e webErr) Error() string { return string(e) }

const errNotManual = webErr("keys are only shown for devices added by hand — app devices keep their key to themselves")

func (w *Web) apiAddClient(rw http.ResponseWriter, r *http.Request) {
	var q struct {
		Name    string `json:"name"`
		Notes   string `json:"notes"`
		KeyType string `json:"key_type"`
	}
	if err := readJSON(r, &q); err != nil || clean(q.Name, 64) == "" {
		errJSON(rw, 400, "name required")
		return
	}
	kt := ntp.KeyType(q.KeyType)
	if !kt.Valid() {
		kt = ntp.AES256
	}
	c, err := w.st.AddManual(clean(q.Name, 64), clean(q.Notes, 500), kt)
	if err != nil {
		errJSON(rw, 500, err.Error())
		return
	}
	info, err := w.manualKeyInfo(c.ID)
	if err != nil {
		errJSON(rw, 500, err.Error())
		return
	}
	writeJSON(rw, 200, info)
}

func (w *Web) apiClientKey(rw http.ResponseWriter, r *http.Request) {
	info, err := w.manualKeyInfo(r.PathValue("id"))
	if err != nil {
		errJSON(rw, 400, err.Error())
		return
	}
	writeJSON(rw, 200, info)
}

func (w *Web) apiClientAction(rw http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var q struct {
		Name  string `json:"name"`
		Notes string `json:"notes"`
	}
	_ = readJSON(r, &q)
	var err error
	switch r.PathValue("action") {
	case "approve":
		var c store.Client
		if c, err = w.st.Approve(id); err == nil {
			log.Printf("admin: approved %s (%s), key %d", c.ID, c.Name, c.Key.KeyID)
		}
	case "block":
		err = w.st.Block(id)
		log.Printf("admin: %s blocked %s (and its MAC addresses)", currentUser(r), id)
	case "unblock":
		err = w.st.Unblock(id)
		log.Printf("admin: %s unblocked %s", currentUser(r), id)
	case "delete":
		err = w.st.Delete(id)
		w.hist.forget(id)
	case "update":
		err = w.st.Update(id, clean(q.Name, 64), clean(q.Notes, 500))
	case "stop-old-key":
		err = w.st.StopOldKey(id)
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

// apiRekey issues new keys to the selected devices (or all approved ones).
// Old keys keep working until each device switches, unless revoke_old is set.
func (w *Web) apiRekey(rw http.ResponseWriter, r *http.Request) {
	var q struct {
		IDs       []string `json:"ids"`
		All       bool     `json:"all"`
		RevokeOld bool     `json:"revoke_old"`
	}
	if err := readJSON(r, &q); err != nil {
		errJSON(rw, 400, "bad request")
		return
	}
	if q.All {
		q.IDs = nil
		for _, c := range w.st.Clients() {
			if c.Status == store.Approved {
				q.IDs = append(q.IDs, c.ID)
			}
		}
	}
	n, err := w.st.Rekey(q.IDs, q.RevokeOld, "")
	if err != nil {
		errJSON(rw, 400, err.Error())
		return
	}
	log.Printf("admin: issued new keys to %d device(s), old keys %s", n, map[bool]string{true: "stopped", false: "valid until each device switches"}[q.RevokeOld])
	writeJSON(rw, 200, map[string]any{"ok": true, "count": n})
}

func (w *Web) apiNewMaster(rw http.ResponseWriter, r *http.Request) {
	var q struct {
		MoveAll bool `json:"move_all"`
	}
	_ = readJSON(r, &q)
	v, err := w.st.NewMaster()
	if err != nil {
		errJSON(rw, 500, err.Error())
		return
	}
	moved := 0
	if q.MoveAll {
		var ids []string
		for _, c := range w.st.Clients() {
			if c.Status == store.Approved {
				ids = append(ids, c.ID)
			}
		}
		moved, _ = w.st.Rekey(ids, false, "")
	}
	log.Printf("admin: new master key v%d (moved %d devices)", v, moved)
	writeJSON(rw, 200, map[string]any{"ok": true, "version": v, "moved": moved})
}

func (w *Web) apiMasterAction(rw http.ResponseWriter, r *http.Request) {
	v, err := strconv.Atoi(r.PathValue("v"))
	if err != nil {
		errJSON(rw, 400, "bad version")
		return
	}
	switch r.PathValue("action") {
	case "move":
		ids := w.st.DevicesOnMaster(v)
		if len(ids) == 0 {
			errJSON(rw, 400, "no devices use that master key")
			return
		}
		n, err := w.st.Rekey(ids, false, "")
		if err != nil {
			errJSON(rw, 400, err.Error())
			return
		}
		writeJSON(rw, 200, map[string]any{"ok": true, "count": n})
	case "retire":
		if err := w.st.RetireMaster(v); err != nil {
			errJSON(rw, 400, err.Error())
			return
		}
		log.Printf("admin: retired master key v%d", v)
		writeJSON(rw, 200, map[string]any{"ok": true})
	default:
		errJSON(rw, 404, "unknown action")
	}
}
