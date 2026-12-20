package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/you/advntp/internal/update"
	"github.com/you/advntp/internal/web"
)

// applyUpdate runs as root from advntp-updater.service when the web page has
// staged a verified update. It verifies the file again with the key built
// into THIS (currently installed) program, swaps the program, restarts the
// service, rolls back if the new one doesn't come up, and reboots if the
// update asks for it.
func applyUpdate(args []string) {
	fs := flag.NewFlagSet("apply-update", flag.ExitOnError)
	dataDir := fs.String("data", "/var/lib/advntp", "data directory")
	service := fs.String("service", "advntpd", "systemd service to restart")
	_ = fs.Parse(args)
	web.DataDir = *dataDir
	dir := filepath.Join(*dataDir, "updates")
	pending := filepath.Join(dir, "pending.advntp")
	defer os.Remove(filepath.Join(dir, "ready")) // stop advntp-updater.path from re-firing
	if os.Geteuid() != 0 {
		log.Fatal("apply-update must run as root (it is started by advntp-updater.service)")
	}
	if _, err := os.Stat(pending); err != nil {
		if _, err := os.Stat(filepath.Join(dir, "setup")); err == nil {
			runSystemSetup(*dataDir) // packages/helpers a program swap can't install
			return
		}
		log.Printf("apply-update: nothing staged")
		return
	}
	fail := func(v string, err error) {
		log.Printf("apply-update: FAILED: %v", err)
		web.WriteUpdateStatus(web.UpdateStatus{State: "failed", Version: v, Message: err.Error()})
		os.Remove(pending)
	}
	// Unpack into a fresh root-only folder, never inside the data folder: the
	// service user owns that, and must not be able to swap the new program
	// between the signature check and its installation.
	work, err := os.MkdirTemp("", "advntp-update-")
	if err != nil {
		fail("", err)
		return
	}
	defer os.RemoveAll(work)
	m, err := update.Open(pending, filepath.Join(work, "files"))
	if err != nil {
		fail("", err)
		return
	}
	if !update.Newer(m.Version, version) {
		fail(m.Version, fmt.Errorf("installed version %s is not older than %s", version, m.Version))
		return
	}
	arch := runtime.GOARCH
	newBin := filepath.Join(work, "files", "advntpd-linux-"+arch)
	if _, err := os.Stat(newBin); err != nil {
		fail(m.Version, fmt.Errorf("the update has no program for this CPU (linux/%s)", arch))
		return
	}
	web.WriteUpdateStatus(web.UpdateStatus{State: "applying", Version: m.Version, Message: "installing", Reboot: m.Reboot})
	out, err := exec.Command(newBin, "version").Output()
	if err != nil || !strings.Contains(string(out), "advntpd") {
		fail(m.Version, errors.New("the new program doesn't run on this machine"))
		return
	}

	cur, err := os.Executable()
	if err == nil {
		cur, err = filepath.EvalSymlinks(cur)
	}
	if err != nil {
		fail(m.Version, err)
		return
	}
	prev := cur + ".prev"
	if err := copyFile(cur, prev); err != nil {
		fail(m.Version, fmt.Errorf("backup failed: %w", err))
		return
	}
	if err := copyFile(newBin, cur+".new"); err != nil || os.Rename(cur+".new", cur) != nil {
		fail(m.Version, fmt.Errorf("could not install the new program: %v", err))
		return
	}
	log.Printf("apply-update: installed %s (was %s), restarting %s", m.Version, version, *service)
	_ = exec.Command("systemctl", "restart", *service).Run()

	// health check: the service must stay up
	ok := false
	for i := 0; i < 10; i++ {
		time.Sleep(time.Second)
		ok = exec.Command("systemctl", "is-active", "--quiet", *service).Run() == nil
	}
	if !ok {
		log.Printf("apply-update: new version did not stay running — rolling back")
		_ = copyFile(prev, cur+".new")
		_ = os.Rename(cur+".new", cur)
		_ = exec.Command("systemctl", "restart", *service).Run()
		fail(m.Version, errors.New("the new version didn't start, so the previous version was restored"))
		return
	}
	os.Remove(pending)
	msg := "installed and running"
	if m.Reboot {
		msg = "installed — rebooting the server"
	}
	web.WriteUpdateStatus(web.UpdateStatus{State: "applied", Version: m.Version, Message: msg, Reboot: m.Reboot})
	if m.Reboot {
		log.Printf("apply-update: rebooting as the update requires")
		time.Sleep(3 * time.Second)
		_ = exec.Command("systemctl", "reboot").Run()
	}
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
