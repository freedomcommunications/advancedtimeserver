package web

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// GPS receiver picker (Dashboard). The web process (unprivileged) lists the
// serial ports and PPS devices it can see and stages the choice; a root job
// (advntp-gps.path → "advntpd apply-gps") writes it to /etc/default/gpsd and
// restarts gpsd.
//
//	<data>/gps/request.json   the choice, written by the web page
//	<data>/gps/apply          trigger for advntp-gps.path
//	<data>/gps/status.json    result, written by the root job

// GPSDefaultsFile is gpsd's settings file (Debian/Ubuntu).
var GPSDefaultsFile = "/etc/default/gpsd"

// ValidGPSPath: the device paths the picker may hand to gpsd.
var ValidGPSPath = regexp.MustCompile(`^/dev/(tty(ACM|USB|AMA|S|THS|XRUSB)[0-9]+|serial[0-9]|pps[0-9]+|serial/by-id/[A-Za-z0-9._:+@-]+|serial/by-path/[A-Za-z0-9._:+@-]+)$`)

type GPSRequest struct {
	Device string `json:"device"` // "" = automatic (USB hotplug)
	PPS    string `json:"pps"`    // "" = none / gpsd finds it
	By     string `json:"by"`
}

type GPSApplyStatus struct {
	State   string    `json:"state"` // queued | applied | failed
	Message string    `json:"message"`
	Device  string    `json:"device"`
	PPS     string    `json:"pps"`
	At      time.Time `json:"at"`
}

type gpsDevice struct {
	Path  string `json:"path"`  // what gets configured (by-id when there is one: survives re-plugging)
	Real  string `json:"real"`  // /dev/ttyACM0
	Label string `json:"label"` // human name
	Kind  string `json:"kind"`  // serial | pps
}

func gpsDir() string { return filepath.Join(DataDir, "gps") }

func WriteGPSStatus(s GPSApplyStatus) {
	s.At = time.Now()
	b, _ := json.MarshalIndent(s, "", "  ")
	_ = os.MkdirAll(gpsDir(), 0o755)
	tmp := filepath.Join(gpsDir(), "status.json.tmp")
	if os.WriteFile(tmp, b, 0o644) == nil {
		_ = os.Rename(tmp, filepath.Join(gpsDir(), "status.json"))
	}
}

func readGPSStatus() *GPSApplyStatus {
	b, err := os.ReadFile(filepath.Join(gpsDir(), "status.json"))
	if err != nil {
		return nil
	}
	var s GPSApplyStatus
	if json.Unmarshal(b, &s) != nil {
		return nil
	}
	return &s
}

// ReadGPSDefaults returns gpsd's configured DEVICES and USBAUTO.
func ReadGPSDefaults() (devices []string, usbAuto bool, ok bool) {
	b, err := os.ReadFile(GPSDefaultsFile)
	if err != nil {
		return nil, true, false
	}
	usbAuto = true
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		k, v, found := strings.Cut(l, "=")
		if !found || strings.HasPrefix(l, "#") {
			continue
		}
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch strings.TrimSpace(k) {
		case "DEVICES":
			devices = strings.Fields(v)
		case "USBAUTO":
			usbAuto = v != "false"
		}
	}
	return devices, usbAuto, true
}

func readTrim(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// usbName finds the USB manufacturer/product of a tty (ttyACM*/ttyUSB*) via sysfs.
func usbName(tty string) string {
	dev, err := filepath.EvalSymlinks(filepath.Join("/sys/class/tty", tty, "device"))
	if err != nil {
		return ""
	}
	for d, i := dev, 0; i < 4 && d != "/"; d, i = filepath.Dir(d), i+1 {
		if p := readTrim(filepath.Join(d, "product")); p != "" {
			if m := readTrim(filepath.Join(d, "manufacturer")); m != "" && !strings.Contains(strings.ToLower(p), strings.ToLower(m)) {
				return m + " " + p
			}
			return p
		}
	}
	return ""
}

// scanGPSDevices lists serial ports a GPS can be on, and PPS devices.
func scanGPSDevices() []gpsDevice {
	var out []gpsDevice
	seen := map[string]bool{}
	// stable names for USB devices first
	byID, _ := filepath.Glob("/dev/serial/by-id/*")
	sort.Strings(byID)
	for _, p := range byID {
		real, err := filepath.EvalSymlinks(p)
		if err != nil || seen[real] {
			continue
		}
		seen[real] = true
		name := strings.TrimPrefix(filepath.Base(p), "usb-")
		name = strings.ReplaceAll(name, "_", " ")
		if i := strings.LastIndex(name, "-if"); i > 0 {
			name = name[:i]
		}
		if u := usbName(filepath.Base(real)); u != "" {
			name = u
		}
		out = append(out, gpsDevice{Path: p, Real: real, Label: filepath.Base(real) + " — " + name + " (USB)", Kind: "serial"})
	}
	var ttys []string
	for _, g := range []string{"/dev/ttyACM*", "/dev/ttyUSB*", "/dev/ttyAMA*", "/dev/ttyTHS*", "/dev/ttyXRUSB*", "/dev/serial0", "/dev/serial1", "/dev/ttyS0", "/dev/ttyS1"} {
		m, _ := filepath.Glob(g)
		ttys = append(ttys, m...)
	}
	for _, p := range ttys {
		real, err := filepath.EvalSymlinks(p)
		if err != nil || seen[real] {
			continue
		}
		seen[real] = true
		label := filepath.Base(real)
		switch {
		case strings.HasPrefix(filepath.Base(p), "serial"):
			label = filepath.Base(p) + " — Raspberry Pi serial/GPIO port (" + filepath.Base(real) + ")"
		case strings.HasPrefix(label, "ttyS"):
			label += " — built-in serial port"
		case strings.HasPrefix(label, "ttyAMA"), strings.HasPrefix(label, "ttyTHS"):
			label += " — board serial/GPIO port"
		default:
			if u := usbName(label); u != "" {
				label += " — " + u + " (USB)"
			} else {
				label += " — USB serial"
			}
		}
		out = append(out, gpsDevice{Path: p, Real: real, Label: label, Kind: "serial"})
	}
	pps, _ := filepath.Glob("/dev/pps*")
	sort.Strings(pps)
	for _, p := range pps {
		label := filepath.Base(p)
		if n := readTrim(filepath.Join("/sys/class/pps", filepath.Base(p), "name")); n != "" {
			label += " — " + n
		}
		out = append(out, gpsDevice{Path: p, Real: p, Label: label + " (PPS)", Kind: "pps"})
	}
	return out
}

func (w *Web) apiGPSDevices(rw http.ResponseWriter, r *http.Request) {
	conf, usbAuto, _ := ReadGPSDefaults()
	_, err := os.Stat("/usr/sbin/gpsd")
	writeJSON(rw, 200, map[string]any{
		"devices":        scanGPSDevices(),
		"configured":     conf,
		"usb_auto":       usbAuto,
		"gpsd_installed": err == nil,
		"gpsd_devices":   w.clock.Status().GPS.Devices,
		"apply":          readGPSStatus(),
	})
}

func (w *Web) apiGPSSetDevice(rw http.ResponseWriter, r *http.Request) {
	var q GPSRequest
	if err := readJSON(r, &q); err != nil {
		errJSON(rw, 400, "bad request")
		return
	}
	for _, p := range []string{q.Device, q.PPS} {
		if p == "" {
			continue
		}
		if !ValidGPSPath.MatchString(p) {
			errJSON(rw, 400, "not a serial or PPS device: "+p)
			return
		}
		if _, err := os.Stat(p); err != nil {
			errJSON(rw, 400, p+" isn't there any more — click Refresh")
			return
		}
	}
	if q.PPS != "" && !strings.HasPrefix(q.PPS, "/dev/pps") {
		errJSON(rw, 400, "the PPS choice must be a /dev/pps device")
		return
	}
	if s := readGPSStatus(); s != nil && s.State == "queued" && time.Since(s.At) < 30*time.Second {
		errJSON(rw, 409, "a GPS change is still being applied")
		return
	}
	q.By = currentUser(r)
	if err := os.MkdirAll(gpsDir(), 0o755); err != nil {
		errJSON(rw, 500, err.Error())
		return
	}
	b, _ := json.Marshal(q)
	if err := os.WriteFile(filepath.Join(gpsDir(), "request.json"), b, 0o644); err != nil {
		errJSON(rw, 500, err.Error())
		return
	}
	WriteGPSStatus(GPSApplyStatus{State: "queued", Message: "waiting for the GPS helper", Device: q.Device, PPS: q.PPS})
	if err := os.WriteFile(filepath.Join(gpsDir(), "apply"), []byte("1"), 0o644); err != nil {
		errJSON(rw, 500, err.Error())
		return
	}
	log.Printf("gps: %s chose device %q pps %q", q.By, q.Device, q.PPS)
	writeJSON(rw, 200, map[string]any{"ok": true})
}

// ApplyGPSRequest is run as root by "advntpd apply-gps": it writes the
// staged choice into gpsd's settings. The caller restarts gpsd.
func ApplyGPSRequest() (GPSRequest, error) {
	var q GPSRequest
	_ = os.Remove(filepath.Join(gpsDir(), "apply"))
	b, err := os.ReadFile(filepath.Join(gpsDir(), "request.json"))
	if err != nil {
		return q, errors.New("no GPS request")
	}
	if err := json.Unmarshal(b, &q); err != nil {
		return q, errors.New("bad GPS request")
	}
	var devs []string
	for _, p := range []string{q.Device, q.PPS} {
		if p == "" {
			continue
		}
		if !ValidGPSPath.MatchString(p) {
			return q, errors.New("refused device path " + p)
		}
		devs = append(devs, p)
	}
	old, _ := os.ReadFile(GPSDefaultsFile)
	set := map[string]string{
		"DEVICES":      `"` + strings.Join(devs, " ") + `"`,
		"GPSD_OPTIONS": `"-n"`,                                                            // read the GPS even when no program is listening
		"USBAUTO":      map[bool]string{true: `"true"`, false: `"false"`}[q.Device == ""], // auto: USB hotplug finds it
		"START_DAEMON": `"true"`,
	}
	var lines []string
	done := map[string]bool{}
	for _, l := range strings.Split(strings.TrimRight(string(old), "\n"), "\n") {
		k, _, found := strings.Cut(strings.TrimSpace(l), "=")
		k = strings.TrimSpace(k)
		if v, ok := set[k]; found && ok && !strings.HasPrefix(strings.TrimSpace(l), "#") {
			if k == "GPSD_OPTIONS" { // keep the admin's own options, just make sure -n is there
				_, cur, _ := strings.Cut(l, "=")
				cur = strings.Trim(strings.TrimSpace(cur), `"'`)
				if !strings.Contains(" "+cur+" ", " -n ") {
					cur = strings.TrimSpace(cur + " -n")
				}
				v = `"` + cur + `"`
			}
			lines = append(lines, k+"="+v)
			done[k] = true
			continue
		}
		if l != "" || len(lines) > 0 {
			lines = append(lines, l)
		}
	}
	for _, k := range []string{"START_DAEMON", "USBAUTO", "DEVICES", "GPSD_OPTIONS"} {
		if !done[k] {
			lines = append(lines, k+"="+set[k])
		}
	}
	if err := os.WriteFile(GPSDefaultsFile, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		return q, err
	}
	return q, nil
}
