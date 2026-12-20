package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/you/advntp/internal/keys"
	"github.com/you/advntp/internal/ntp"
)

var version = "1.1.0"

// DeviceKey is the one key this device holds: exactly what the server sent.
type DeviceKey struct {
	ID     uint32      `json:"id"`
	Type   ntp.KeyType `json:"type"`
	Secret string      `json:"secret"` // base64
	Issued time.Time   `json:"issued"`
}

func (k *DeviceKey) raw() []byte {
	b, _ := base64.StdEncoding.DecodeString(k.Secret)
	return b
}

// Config is everything the client stores (file mode 0600). Besides the server
// address and its pinned certificate, the only secret is the device key — and,
// only while waiting for approval, a one-time private key used to receive it.
type Config struct {
	Server      string     `json:"server"`      // https://host:8443
	Fingerprint string     `json:"fingerprint"` // pinned TLS cert SHA-256
	SystemTLS   bool       `json:"system_tls"`  // CA-signed cert: verify normally
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	NTPHost     string     `json:"ntp_host"`
	NTPPort     int        `json:"ntp_port,omitempty"`
	Status      string     `json:"status"` // pending | approved | blocked
	Key         *DeviceKey `json:"key,omitempty"`
	PendingPriv string     `json:"pending_priv,omitempty"` // one-time X25519 private key, deleted when the key arrives
	IntervalSec int        `json:"interval_sec,omitempty"`
	SetClock    *bool      `json:"set_clock,omitempty"`
}

func (c *Config) interval() time.Duration {
	if c.IntervalSec < 16 {
		return 64 * time.Second
	}
	return time.Duration(c.IntervalSec) * time.Second
}

// systemDir holds the config of the system-wide agent (service).
func systemDir() string {
	switch runtime.GOOS {
	case "windows":
		pd := os.Getenv("ProgramData")
		if pd == "" {
			pd = `C:\ProgramData`
		}
		return filepath.Join(pd, "advntp")
	case "darwin":
		return "/Library/Application Support/advntp"
	default:
		return "/etc/advntp"
	}
}

func userDir() string {
	d, _ := os.UserConfigDir()
	return filepath.Join(d, "advntp")
}

func isRoot() bool { return runtime.GOOS != "windows" && os.Geteuid() == 0 }

func defaultCfgPath() string {
	if runtime.GOOS == "windows" || isRoot() {
		return filepath.Join(systemDir(), "client.json")
	}
	return filepath.Join(userDir(), "client.json")
}

var errNotRegistered = errors.New("not registered yet — run: " + progName + " register -server SERVER")

func loadCfg(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, errNotRegistered
		}
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	if c.ID == "" || (c.Key == nil && c.PendingPriv == "" && c.Status != "blocked") {
		// registration from an older version (or a broken file): start over
		return nil, errors.New("this registration is from an older version — register again (advntp-client forget, then register)")
	}
	return &c, nil
}

func saveCfg(path string, c *Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ---------- HTTPS with certificate pinning ----------

func httpClient(c *Config) *http.Client {
	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if !c.SystemTLS {
		pin := c.Fingerprint
		tc.InsecureSkipVerify = true // replaced by the pin check below
		tc.VerifyPeerCertificate = func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errors.New("no server certificate")
			}
			h := sha256.Sum256(raw[0])
			if hex.EncodeToString(h[:]) != pin {
				return errors.New("server certificate changed! (possible attack, or the server was reinstalled — register again)")
			}
			return nil
		}
	}
	return &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{TLSClientConfig: tc, Proxy: http.ProxyFromEnvironment}}
}

func normalizeServer(server string) (string, *url.URL, error) {
	server = strings.TrimSpace(server)
	if server == "" {
		return "", nil, errors.New("server address is required, e.g. 192.168.1.10")
	}
	if !strings.Contains(server, "://") {
		server = "https://" + server
	}
	server = strings.TrimRight(server, "/")
	u, err := url.Parse(server)
	if err != nil || u.Hostname() == "" {
		return "", nil, fmt.Errorf("bad server address %q", server)
	}
	if u.Port() == "" && u.Scheme == "https" {
		u.Host = net.JoinHostPort(u.Hostname(), "8443")
		server = u.String()
	}
	return server, u, nil
}

func fetchFingerprint(server string) (string, error) {
	_, u, err := normalizeServer(server)
	if err != nil {
		return "", err
	}
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 8 * time.Second}, "tcp", u.Host, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		return "", fmt.Errorf("cannot reach server: %w", err)
	}
	defer conn.Close()
	certs := conn.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return "", errors.New("no certificate")
	}
	h := sha256.Sum256(certs[0].Raw)
	return hex.EncodeToString(h[:]), nil
}

func postJSON(c *Config, path string, body, out any) (int, error) {
	b, _ := json.Marshal(body)
	resp, err := httpClient(c).Post(c.Server+path, "application/json", bytes.NewReader(b))
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil && resp.StatusCode == 200 {
		return resp.StatusCode, fmt.Errorf("bad reply from server: %w", err)
	}
	return resp.StatusCode, nil
}

// ---------- device identity & health ----------

// macAddrs lists this machine's hardware (MAC) addresses, skipping loopback
// and common virtual adapters. The server uses them to block devices.
func macAddrs() []string {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	skip := []string{"docker", "veth", "br-", "virbr", "vmnet", "vboxnet", "utun", "awdl", "llw", "bridge", "tun", "tap", "zt", "tailscale", "wg"}
	var out []string
	for _, i := range ifs {
		if i.Flags&net.FlagLoopback != 0 || len(i.HardwareAddr) != 6 {
			continue
		}
		name := strings.ToLower(i.Name)
		virtual := false
		for _, p := range skip {
			if strings.HasPrefix(name, p) {
				virtual = true
				break
			}
		}
		if !virtual {
			out = append(out, i.HardwareAddr.String())
		}
	}
	return out
}

// Report is the health information sent with each check-in (shown on the
// server dashboard).
type Report struct {
	OffsetMs float64   `json:"offset_ms"`
	DelayMs  float64   `json:"delay_ms"`
	Stratum  int       `json:"stratum"`
	LastSync time.Time `json:"last_sync"`
	Synced   bool      `json:"synced"`
	Mode     string    `json:"mode"` // system | app | cli
	SetClock bool      `json:"set_clock"`
	Version  string    `json:"version"`
	OS       string    `json:"os"`
	Hostname string    `json:"hostname"`
	Error    string    `json:"error,omitempty"`

	// pushed updates (see remote.go)
	Caps         []string `json:"caps,omitempty"`
	UpdateJob    string   `json:"update_job,omitempty"`
	UpdateState  string   `json:"update_state,omitempty"`
	UpdateMsg    string   `json:"update_msg,omitempty"`
	RebootNeeded bool     `json:"reboot_needed,omitempty"`

	Relay *RelayStats `json:"relay,omitempty"` // Advanced Time Relay only
}

// RelayStats: what a relay reports about the plain NTP it serves.
type RelayStats struct {
	Serving  bool     `json:"serving"`            // listening on port 123
	Synced   bool     `json:"synced"`             // its own clock is synced, so it answers
	Devices  int      `json:"devices"`            // devices served in the last 24 hours
	Requests uint64   `json:"requests"`           // answered since start
	Refused  uint64   `json:"refused"`            // from outside its local networks
	Networks []string `json:"networks,omitempty"` // all its local networks
	Served   []string `json:"served,omitempty"`   // the ones it serves (chosen on the server; default all)
	Error    string   `json:"error,omitempty"`
}

func newReport(mode string, setClock bool, r *ntp.Result, at time.Time, lastErr string) *Report {
	rep := &Report{Mode: mode, SetClock: setClock, Version: version, OS: osName(), Hostname: hostName(), Error: lastErr}
	if r != nil {
		rep.OffsetMs, rep.DelayMs, rep.Stratum, rep.LastSync = ms(r.Offset), ms(r.Delay), int(r.Stratum), at
		rep.Synced = r.Leap != ntp.LeapUnsync
	}
	return rep
}

// changeServer points a registered device at a new server address (e.g. the
// server's IP changed). The server must present the same pinned certificate.
func changeServer(c *Config, server string) error {
	srv, u, err := normalizeServer(server)
	if err != nil {
		return err
	}
	if !c.SystemTLS {
		fp, err := fetchFingerprint(srv)
		if err != nil {
			return err
		}
		if fp != c.Fingerprint {
			return errors.New("that address is a different server (certificate doesn't match) — to use another server, forget this registration and register again")
		}
	}
	c.Server, c.NTPHost = srv, u.Hostname()
	return nil
}

// ---------- registration ----------

type RegisterOpts struct {
	Server, Name, Username, Password, Fingerprint string
	SystemTLS                                     bool
}

// registerCore asks the server for a key, proving it with the admin login.
// The returned config (not yet saved) holds a one-time private key; the key
// itself arrives later, sealed to it, once the admin approves.
func registerCore(o RegisterOpts) (*Config, error) {
	server, u, err := normalizeServer(o.Server)
	if err != nil {
		return nil, err
	}
	host := hostName()
	if strings.TrimSpace(o.Name) == "" {
		o.Name = host
	}
	c := &Config{Server: server, SystemTLS: o.SystemTLS, Name: o.Name, NTPHost: u.Hostname(),
		Fingerprint: strings.ToLower(strings.ReplaceAll(o.Fingerprint, ":", ""))}
	if !c.SystemTLS && u.Scheme == "https" {
		got, err := fetchFingerprint(server)
		if err != nil {
			return nil, err
		}
		if c.Fingerprint != got {
			return nil, fmt.Errorf("certificate fingerprint mismatch: server presented %s", got)
		}
	}
	priv, pub, err := keys.NewEphemeral()
	if err != nil {
		return nil, err
	}
	var out struct{ ID, Status, Error string }
	code, err := postJSON(c, "/api/device/register", map[string]any{
		"username": o.Username, "password": o.Password, "name": o.Name, "hostname": host,
		"os": osName(), "device_pub": pub, "macs": macAddrs(),
	}, &out)
	if err != nil {
		return nil, err
	}
	if code != 200 {
		if out.Error == "" {
			out.Error = http.StatusText(code)
		}
		return nil, errors.New(out.Error)
	}
	if out.Status == "blocked" {
		return nil, errors.New("registration blocked: the server admin blocked this device")
	}
	c.ID, c.Status = out.ID, out.Status
	c.PendingPriv = base64.StdEncoding.EncodeToString(priv)
	return c, nil
}

// installKey stores a key payload as the device's only key.
func installKey(c *Config, plain []byte) error {
	var p keys.KeyPayload
	if err := json.Unmarshal(plain, &p); err != nil {
		return err
	}
	if !p.KeyType.Valid() || len(p.Key) != p.KeyType.KeyLen() || p.KeyID == 0 {
		return errors.New("server sent an invalid key")
	}
	c.Key = &DeviceKey{ID: p.KeyID, Type: p.KeyType, Secret: base64.StdEncoding.EncodeToString(p.Key), Issued: p.Issued}
	if p.NTPPort != 0 {
		c.NTPPort = p.NTPPort
	}
	return nil
}

// pollStatus asks pending / blocked / approved and, once approved, opens the
// sealed key with the one-time private key (then forgets that private key).
func pollStatus(c *Config) (changed bool, err error) {
	var out struct {
		Status string       `json:"status"`
		Error  string       `json:"error"`
		Key    *keys.Sealed `json:"key"`
	}
	code, err := postJSON(c, "/api/device/status", map[string]string{"id": c.ID}, &out)
	if err != nil {
		return false, err
	}
	if code != 200 {
		return false, fmt.Errorf("server: %s", out.Error)
	}
	switch out.Status {
	case "approved":
		if c.Key == nil && c.PendingPriv != "" && out.Key != nil {
			priv, _ := base64.StdEncoding.DecodeString(c.PendingPriv)
			plain, err := keys.OpenOnDevice(priv, c.ID, *out.Key)
			if err != nil {
				return false, err
			}
			if err := installKey(c, plain); err != nil {
				return false, err
			}
			c.PendingPriv = ""
			c.Status = "approved"
			return true, nil
		}
	case "blocked":
		if c.Status != "blocked" || c.PendingPriv != "" {
			c.Status, c.PendingPriv, c.Key = "blocked", "", nil
			return true, nil
		}
	case "pending":
		if c.Status != "pending" {
			c.Status = "pending"
			return true, nil
		}
	}
	return false, nil
}

// checkin proves the device holds its key and collects a new key if the
// admin issued one. The reply is verified with the same key before acting.
// Returns what happened: "" (nothing), "rekeyed" or "blocked".
func checkin(c *Config, rep *Report) (string, error) {
	if c.Key == nil {
		return "", errors.New("no key")
	}
	raw := c.Key.raw()
	q := map[string]any{"id": c.ID, "key_id": c.Key.ID, "ts": time.Now().Unix(), "nonce": hex.EncodeToString(keys.Random(16)),
		"report": rep, "macs": macAddrs()}
	q["sig"] = keys.Sign(raw, "checkin", c.ID, strconv.FormatUint(uint64(c.Key.ID), 10),
		strconv.FormatInt(q["ts"].(int64), 10), q["nonce"].(string))
	var out struct {
		Status   string       `json:"status"`
		Signed   bool         `json:"signed"`
		Sig      string       `json:"sig"`
		Rekey    *keys.Sealed `json:"rekey"`
		Error    string       `json:"error"`
		Cmd      string       `json:"cmd"`       // pushed update / reboot (JSON), signed separately
		CmdSig   string       `json:"cmd_sig"`   // over "checkin-cmd", id, nonce, cmd
		Prefs    string       `json:"prefs"`     // display preferences (JSON), signed separately
		PrefsSig string       `json:"prefs_sig"` // over "checkin-prefs", id, nonce, prefs
	}
	code, err := postJSON(c, "/api/device/checkin", q, &out)
	if err != nil {
		return "", err
	}
	if code != 200 {
		return "", fmt.Errorf("check-in refused: %s", out.Error)
	}
	if !out.Signed {
		// The server doesn't know this device or key (deleted, or its master
		// key was retired). Can't be verified, so keep the key and report it.
		return "", errors.New("the server no longer accepts this device's key (key stopped, device deleted, or its master key retired) — register again")
	}
	rekeyData := ""
	if out.Rekey != nil {
		rekeyData = out.Rekey.Data
	}
	if !keys.VerifySig(raw, out.Sig, "checkin-reply", c.ID, q["nonce"].(string), out.Status, rekeyData) {
		return "", errors.New("check-in reply failed verification — ignored")
	}
	if out.Status == "blocked" {
		c.Status, c.Key, c.PendingPriv = "blocked", nil, ""
		return "blocked", nil
	}
	if out.Prefs != "" && keys.VerifySig(raw, out.PrefsSig, "checkin-prefs", c.ID, q["nonce"].(string), out.Prefs) {
		setServerPrefs(out.Prefs)
	}
	if out.Rekey != nil {
		plain, err := keys.OpenWithKey(raw, c.ID, *out.Rekey)
		if err != nil {
			return "", err
		}
		if err := installKey(c, plain); err != nil { // replaces the old key: only one key is kept
			return "", err
		}
		return "rekeyed", nil
	}
	if out.Cmd != "" {
		if !keys.VerifySig(raw, out.CmdSig, "checkin-cmd", c.ID, q["nonce"].(string), out.Cmd) {
			return "", errors.New("command from server failed verification — ignored")
		}
		return "cmd:" + out.Cmd, nil
	}
	return "", nil
}

func ntpAddr(c *Config) string {
	p := c.NTPPort
	if p == 0 {
		p = 123
	}
	return net.JoinHostPort(c.NTPHost, strconv.Itoa(p))
}

func ntpKey(c *Config) (*ntp.Key, error) {
	if c.Key == nil {
		return nil, errors.New("no key yet (registration " + c.Status + ")")
	}
	return &ntp.Key{ID: c.Key.ID, Type: c.Key.Type, Raw: c.Key.raw()}, nil
}

// bestOf takes n samples and returns the one with the lowest delay.
func bestOf(c *Config, n int) (*ntp.Result, error) {
	k, err := ntpKey(c)
	if err != nil {
		return nil, err
	}
	var best *ntp.Result
	var lastErr error
	for i := 0; i < n; i++ {
		r, err := ntp.Query(ntpAddr(c), k, 3*time.Second)
		if err != nil {
			lastErr = err
		} else if best == nil || r.Delay < best.Delay {
			best = r
		}
		if i < n-1 {
			time.Sleep(250 * time.Millisecond)
		}
	}
	if best == nil {
		return nil, lastErr
	}
	return best, nil
}

func ms(d time.Duration) float64 { return float64(d.Nanoseconds()) / 1e6 }

// statusText is the human wording for the three registration states.
func statusText(s string) string {
	switch s {
	case "approved":
		return "registration successful"
	case "blocked":
		return "registration blocked"
	}
	return "registration pending"
}

// requireApproved refuses to make this device's time client the system
// default until its registration is successful (it holds a key).
func requireApproved(importPath string) error {
	p := importPath
	if p == "" {
		p = systemConfigPath()
	}
	c, err := loadCfg(p)
	if err != nil || c.Key == nil {
		st := "not registered"
		if err == nil {
			st = statusText(c.Status)
		}
		return fmt.Errorf("can't become the system time client yet (%s) — register this device and wait until the registration is successful", st)
	}
	return nil
}
