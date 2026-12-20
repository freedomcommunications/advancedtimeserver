package web

import (
	"log"
	"net"
	"net/http"
	"sort"
)

// apiRelayNets sets which of a relay's local networks it serves plain NTP to.
// An empty list means all of them. The relay picks the choice up at its next
// check-in (signed, with the other preferences).
func (w *Web) apiRelayNets(rw http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	c, ok := w.st.Get(id)
	if !ok {
		errJSON(rw, 404, "no such client")
		return
	}
	if c.Report == nil || c.Report.Mode != "relay" {
		errJSON(rw, 400, "that client isn't an Advanced Time Relay")
		return
	}
	var q struct {
		Networks []string `json:"networks"`
	}
	if err := readJSON(r, &q); err != nil {
		errJSON(rw, 400, "bad request")
		return
	}
	var nets []string
	seen := map[string]bool{}
	for _, s := range q.Networks {
		_, n, err := net.ParseCIDR(s)
		if err != nil {
			errJSON(rw, 400, "not a network: "+s)
			return
		}
		if k := n.String(); !seen[k] {
			seen[k] = true
			nets = append(nets, k)
		}
	}
	if len(nets) > 16 {
		errJSON(rw, 400, "too many networks")
		return
	}
	sort.Strings(nets)
	if err := w.st.SetRelayNets(id, nets); err != nil {
		errJSON(rw, 500, err.Error())
		return
	}
	log.Printf("relay %s (%s): %s set networks to %v (empty = all)", c.Name, id, currentUser(r), nets)
	writeJSON(rw, 200, map[string]any{"ok": true, "networks": nets})
}
