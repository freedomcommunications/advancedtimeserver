package main

import (
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/you/advntp/internal/web"
)

// System setup that a web update can't do by swapping the program alone
// (packages, gpsd settings, root helper units). The web process (unprivileged)
// asks for it by writing <data>/updates/setup and touching updates/ready;
// advntp-updater.service then runs "advntpd apply-update" as root, which runs
// this. It is safe to run any number of times.

// setupVersion goes up whenever systemSetupScript changes.
const setupVersion = "1.0.7"

const systemSetupScript = `
set -u
export DEBIAN_FRONTEND=noninteractive
log() { echo "system-setup: $*"; }
# ---- GPS packages ----
need=""
for p in gpsd gpsd-clients pps-tools gpsd-tools setserial; do
  dpkg -s "$p" >/dev/null 2>&1 && continue
  apt-cache show "$p" >/dev/null 2>&1 || continue
  need="$need $p"
done
if [ -n "$need" ]; then
  log "installing$need"
  apt-get update -q >/dev/null 2>&1 || log "apt-get update failed (offline?)"
  apt-get install -y -q --no-install-recommends $need || { log "package install failed"; exit 3; }
fi
# ---- gpsd settings ----
GPSD_DEF=/etc/default/gpsd
[ -f "$GPSD_DEF" ] || printf 'START_DAEMON="true"\nUSBAUTO="true"\nDEVICES=""\nGPSD_OPTIONS="-n"\n' >"$GPSD_DEF"
gpsd_set() {
  if grep -q "^$1=" "$GPSD_DEF"; then sed -i "s|^$1=.*|$1=\"$2\"|" "$GPSD_DEF"; else echo "$1=\"$2\"" >>"$GPSD_DEF"; fi
}
gpsd_set START_DAEMON true
grep -q '^USBAUTO=' "$GPSD_DEF" || gpsd_set USBAUTO true
grep -q '^DEVICES=' "$GPSD_DEF" || gpsd_set DEVICES ""
OPTS="$(grep '^GPSD_OPTIONS=' "$GPSD_DEF" | head -1 | cut -d= -f2- | tr -d "\"'")"
case " $OPTS " in *" -n "*) ;; *) gpsd_set GPSD_OPTIONS "$(echo "$OPTS -n" | sed 's/^ *//')" ;; esac
echo pps_ldisc >/etc/modules-load.d/advntp-gps.conf
modprobe pps_ldisc 2>/dev/null || true
# ---- Dashboard GPS picker helper ----
mkdir -p "$DATA/gps"
chown advntp:advntp "$DATA/gps" 2>/dev/null || true
cat >/etc/systemd/system/advntp-gps.path <<EOF
[Unit]
Description=Advanced Time Server — watch for a GPS receiver picked on the Dashboard

[Path]
PathExists=$DATA/gps/apply
Unit=advntp-gps.service

[Install]
WantedBy=multi-user.target
EOF
cat >/etc/systemd/system/advntp-gps.service <<EOF
[Unit]
Description=Advanced Time Server — apply the GPS receiver picked on the Dashboard

[Service]
Type=oneshot
ExecStart=$BIN apply-gps -data $DATA
EOF
systemctl daemon-reload
systemctl enable --now advntp-gps.path || { log "could not start the GPS helper (advntp-gps.path)"; exit 4; }
systemctl enable gpsd.socket 2>/dev/null || true
systemctl restart gpsd.socket gpsd 2>/dev/null || true
log "done"
`

func setupDoneFile(dataDir string) string { return filepath.Join(dataDir, "updates", "setup-done") }

// requestSystemSetup is called by the running server (unprivileged) at start:
// if this version's system setup hasn't run yet, it asks the root updater.
// It waits a little first: the updater that just installed this program is
// still finishing (and clears its trigger when it exits).
func requestSystemSetup(dataDir string) {
	go func() {
		time.Sleep(setupDelay)
		askSystemSetup(dataDir)
	}()
}

var setupDelay = 30 * time.Second

func askSystemSetup(dataDir string) {
	dir := filepath.Join(dataDir, "updates")
	if b, _ := os.ReadFile(setupDoneFile(dataDir)); strings.TrimSpace(string(b)) == setupVersion {
		return
	}
	if _, err := os.Stat(filepath.Join(dir, "setup-failed")); err == nil {
		return // shown on the update card; sudo advntp-update fixes it
	}
	if _, err := os.Stat(filepath.Join(dir, "pending.advntp")); err == nil {
		return // an update is about to be applied; the new version asks again
	}
	_ = os.MkdirAll(dir, 0o755)
	if os.WriteFile(filepath.Join(dir, "setup"), []byte(setupVersion), 0o644) == nil {
		_ = os.WriteFile(filepath.Join(dir, "ready"), []byte("setup"), 0o644)
		log.Printf("asking the updater to finish system setup %s (GPS tools)", setupVersion)
	}
}

// runSystemSetup runs as root inside apply-update.
func runSystemSetup(dataDir string) {
	req := filepath.Join(dataDir, "updates", "setup")
	if _, err := os.Stat(req); err != nil {
		return
	}
	bin, err := os.Executable()
	if err == nil {
		bin, _ = filepath.EvalSymlinks(bin)
	}
	web.WriteUpdateStatus(web.UpdateStatus{State: "applying", Version: version, Message: "finishing the update: installing GPS tools"})
	cmd := exec.Command("bash", "-c", systemSetupScript)
	cmd.Env = append(os.Environ(), "BIN="+bin, "DATA="+dataDir, "PATH=/usr/sbin:/usr/bin:/sbin:/bin")
	out, err := cmd.CombinedOutput()
	log.Printf("%s", out)
	if err != nil {
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		web.WriteUpdateStatus(web.UpdateStatus{State: "failed", Version: version,
			Message: "GPS tools setup failed: " + lines[len(lines)-1] + " — run sudo advntp-update on the server"})
		_ = os.WriteFile(filepath.Join(dataDir, "updates", "setup-failed"), out, 0o644) // no retry loop
		_ = os.Remove(req)
		return
	}
	_ = os.WriteFile(setupDoneFile(dataDir), []byte(setupVersion), 0o644)
	_ = os.Remove(req)
	web.WriteUpdateStatus(web.UpdateStatus{State: "applied", Version: version, Message: "installed and running (GPS tools ready)"})
}
