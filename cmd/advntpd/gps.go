package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/you/advntp/internal/web"
)

// applyGPS runs as root from advntp-gps.service when the Dashboard picks a
// GPS receiver: it writes the choice into /etc/default/gpsd and restarts gpsd.
func applyGPS(args []string) {
	fs := flag.NewFlagSet("apply-gps", flag.ExitOnError)
	dataDir := fs.String("data", "/var/lib/advntp", "data directory")
	_ = fs.Parse(args)
	web.DataDir = *dataDir

	fail := func(q web.GPSRequest, msg string) {
		fmt.Fprintln(os.Stderr, "apply-gps:", msg)
		web.WriteGPSStatus(web.GPSApplyStatus{State: "failed", Message: msg, Device: q.Device, PPS: q.PPS})
		os.Exit(1)
	}
	q, err := web.ApplyGPSRequest()
	if err != nil {
		fail(q, err.Error())
	}
	if q.PPS != "" || strings.Contains(q.Device, "tty") {
		_ = exec.Command("modprobe", "pps_ldisc").Run() // PPS on a serial line's DCD pin
	}
	out, err := exec.Command("systemctl", "restart", "gpsd.socket", "gpsd").CombinedOutput()
	if err != nil {
		fail(q, "restarting gpsd failed: "+strings.TrimSpace(string(out)))
	}
	time.Sleep(2 * time.Second)
	if st, _ := exec.Command("systemctl", "is-active", "gpsd").Output(); strings.TrimSpace(string(st)) != "active" {
		fail(q, "gpsd didn't stay running — check the receiver (journalctl -u gpsd)")
	}
	msg := "gpsd now reads " + q.Device
	switch {
	case q.Device == "":
		msg = "gpsd set to find USB GPS receivers automatically"
	case q.PPS != "":
		msg += " with PPS from " + q.PPS
	}
	web.WriteGPSStatus(web.GPSApplyStatus{State: "applied", Message: msg, Device: q.Device, PPS: q.PPS})
	fmt.Println(msg)
}
