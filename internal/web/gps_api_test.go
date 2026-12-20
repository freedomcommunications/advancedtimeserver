package web

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestApplyGPSRequest(t *testing.T) {
	dir := t.TempDir()
	DataDir = dir
	GPSDefaultsFile = filepath.Join(dir, "gpsd")
	os.WriteFile(GPSDefaultsFile, []byte("# gpsd\nSTART_DAEMON=\"true\"\nGPSD_OPTIONS=\"-G\"\nDEVICES=\"\"\nUSBAUTO=\"true\"\n"), 0o644)
	os.MkdirAll(gpsDir(), 0o755)
	os.WriteFile(filepath.Join(gpsDir(), "request.json"), []byte(`{"device":"/dev/serial/by-id/usb-u-blox_AG_GNSS_receiver-if00","pps":"/dev/pps0"}`), 0o644)
	if _, err := ApplyGPSRequest(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(GPSDefaultsFile)
	got := string(b)
	for _, want := range []string{`DEVICES="/dev/serial/by-id/usb-u-blox_AG_GNSS_receiver-if00 /dev/pps0"`, `GPSD_OPTIONS="-G -n"`, `USBAUTO="false"`, "# gpsd\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	devs, auto, ok := ReadGPSDefaults()
	if !ok || auto || len(devs) != 2 {
		t.Errorf("ReadGPSDefaults = %v %v %v", devs, auto, ok)
	}
	// hostile path refused
	os.WriteFile(filepath.Join(gpsDir(), "request.json"), []byte(`{"device":"/etc/shadow"}`), 0o644)
	if _, err := ApplyGPSRequest(); err == nil {
		t.Error("bad path accepted")
	}
	for _, p := range []string{"/dev/ttyACM0", "/dev/serial0", "/dev/pps1", "/dev/ttyAMA0"} {
		if !ValidGPSPath.MatchString(p) {
			t.Error("rejected", p)
		}
	}
	for _, p := range []string{"/dev/sda", "/dev/serial/by-id/../../sda", "/dev/ttyACM0 -F /tmp/x"} {
		if ValidGPSPath.MatchString(p) {
			t.Error("accepted", p)
		}
	}
	_ = scanGPSDevices()
}
