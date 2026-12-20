// advntp-client: registers with an Advanced Time Server server (admin login
// required), waits for approval, then gets authenticated time from it. Also
// runs as a background agent with a local control API used by the desktop app.
package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/you/advntp/internal/ntp"
)

func usage() {
	fmt.Fprintf(os.Stderr, `advntp-client %s — Advanced Time Client (for Advanced Time Server)

Usage:
  advntp-client register -server HOST [-name NAME]
                                 asks for the server's admin username + password,
                                 then waits for approval
  advntp-client wait             keep waiting for approval
  advntp-client status           registration status + key info (checks in)
  advntp-client query            ask the server for time (shows offset)
  advntp-client sync             query once and set this computer's clock (admin/root)
  advntp-client run [-set]       keep checking in and querying; with -set keep the clock in sync
  advntp-client set-server -server HOST
                                 the server moved to a new IP/name (same server)
  advntp-client forget           delete this device's registration and key

  advntp-client install-service [-import FILE]
                                 (admin/root) become the OS time client:
                                 Windows: SYSTEM startup task + disables Windows Time
                                 Linux:   systemd service + disables timesyncd/chrony
  advntp-client uninstall-service
                                 give time-keeping back to the OS
  advntp-client agent [-system]  background agent used by the desktop app

Global flag: -config PATH  (default %s)
`, version, defaultCfgPath())
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	migrateLegacyDirs()
	cmd, args := os.Args[1], os.Args[2:]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	var cfgPath string
	fs.StringVar(&cfgPath, "config", defaultCfgPath(), "config file")
	var err error
	switch cmd {
	case "register":
		server := fs.String("server", "", "server, e.g. 192.168.1.10 or https://192.168.1.10:8443")
		name := fs.String("name", "", "device name shown to the admin (default: hostname)")
		user := fs.String("user", "", "admin username (asked if empty)")
		pwStdin := fs.Bool("password-stdin", false, "read the admin password from stdin (for scripts)")
		fp := fs.String("fingerprint", "", "expected TLS cert SHA-256 (skips the prompt)")
		sysTLS := fs.Bool("system-tls", false, "server has a CA-signed cert; verify normally")
		yes := fs.Bool("yes", false, "trust the server certificate without asking")
		_ = fs.Parse(args)
		err = cliRegister(cfgPath, RegisterOpts{Server: *server, Name: *name, Username: *user,
			Fingerprint: *fp, SystemTLS: *sysTLS}, *yes, *pwStdin)
	case "wait":
		_ = fs.Parse(args)
		err = cliWait(cfgPath)
	case "status":
		_ = fs.Parse(args)
		err = cliStatus(cfgPath)
	case "query":
		n := fs.Int("n", 4, "number of samples")
		_ = fs.Parse(args)
		err = withCfg(cfgPath, func(c *Config) error { _, e := cliQuery(c, *n); return e })
	case "sync":
		_ = fs.Parse(args)
		err = withCfg(cfgPath, func(c *Config) error { return cliSync(c, 0) })
	case "run":
		set := fs.Bool("set", false, "set the system clock")
		iv := fs.Duration("interval", 64*time.Second, "poll interval")
		thr := fs.Duration("threshold", 25*time.Millisecond, "(ignored: small offsets are now slewed, big ones stepped)")
		_ = fs.Parse(args)
		err = withCfg(cfgPath, func(c *Config) error { return cliRun(cfgPath, c, *set, *iv, *thr) })
	case "set-server":
		server := fs.String("server", "", "new server address")
		_ = fs.Parse(args)
		err = withCfg(cfgPath, func(c *Config) error {
			if err := changeServer(c, *server); err != nil {
				return err
			}
			if err := saveCfg(cfgPath, c); err != nil {
				return err
			}
			fmt.Println("server address changed to", c.Server)
			return nil
		})
	case "forget":
		_ = fs.Parse(args)
		err = os.Remove(cfgPath)
		if err == nil {
			fmt.Println("registration and key deleted from this device")
		}
	case "agent":
		system := fs.Bool("system", false, "run as the system-wide agent (service mode)")
		listen := fs.String("listen", "", "control API address (default 127.0.0.1:47123 with -system, else 127.0.0.1:0)")
		_ = fs.Parse(args)
		if *system && cfgPath == defaultCfgPath() {
			cfgPath = systemConfigPath()
		}
		err = runAgent(cfgPath, *system, *listen)
	case "install-service":
		imp := fs.String("import", "", "copy this registration (client.json) into the system config")
		_ = fs.Parse(args)
		err = installService(*imp)
	case "uninstall-service":
		_ = fs.Parse(args)
		err = uninstallService()
	case "version":
		fmt.Println(progName, version)
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func systemConfigPath() string { return systemDir() + string(os.PathSeparator) + "client.json" }

func withCfg(path string, f func(*Config) error) error {
	c, err := loadCfg(path)
	if err != nil {
		return err
	}
	return f(c)
}

var stdin = bufio.NewReader(os.Stdin)

func readLine(label string) string {
	fmt.Fprint(os.Stderr, label)
	l, _ := stdin.ReadString('\n')
	return strings.TrimSpace(l)
}

func cliRegister(path string, o RegisterOpts, yes, pwStdin bool) error {
	server, u, err := normalizeServer(o.Server)
	if err != nil {
		return err
	}
	o.Server = server
	if !o.SystemTLS && u.Scheme == "https" && o.Fingerprint == "" {
		got, err := fetchFingerprint(server)
		if err != nil {
			return err
		}
		if !yes {
			fmt.Printf("Server certificate SHA-256:\n  %s\n", got)
			fmt.Println("It should match the fingerprint the server installer printed.")
			if a := strings.ToLower(readLine("Trust this server? [y/N]: ")); a != "y" && a != "yes" {
				return errors.New("aborted")
			}
		}
		o.Fingerprint = got
	}
	fmt.Println("A key is only issued after the server's admin login is entered here.")
	if o.Username == "" {
		o.Username = readLine("Admin username: ")
	}
	if pwStdin {
		l, _ := stdin.ReadString('\n')
		o.Password = strings.TrimRight(l, "\r\n")
	} else {
		o.Password = readPassword("Admin password: ")
	}
	c, err := registerCore(o)
	o.Password = ""
	if err != nil {
		return err
	}
	if err := saveCfg(path, c); err != nil {
		return err
	}
	fmt.Printf("Sent as %q — %s.\n", c.Name, statusText(c.Status))
	return cliWait(path)
}

func cliWait(path string) error {
	c, err := loadCfg(path)
	if err != nil {
		return err
	}
	if c.Key != nil {
		fmt.Println("Registration successful (this device already has its key).")
		return nil
	}
	if c.Status == "blocked" {
		return errors.New("registration blocked by the server admin")
	}
	fmt.Printf("Registration pending — approve %q on %s/admin\nWaiting (Ctrl-C to stop; resume with: %s wait) ", c.Name, c.Server, progName)
	for {
		changed, err := pollStatus(c)
		if err != nil {
			fmt.Println()
			return err
		}
		if changed {
			if err := saveCfg(path, c); err != nil {
				return err
			}
		}
		switch {
		case c.Key != nil:
			fmt.Printf("\nRegistration successful. Key %d (%s) saved to %s\n", c.Key.ID, keyAlg(c.Key.Type), path)
			_, err := cliQuery(c, 4)
			return err
		case c.Status == "blocked":
			fmt.Println()
			return errors.New("registration blocked by the server admin")
		}
		fmt.Print(".")
		time.Sleep(5 * time.Second)
	}
}

func keyAlg(t ntp.KeyType) string {
	switch t {
	case ntp.AES256:
		return "AES-256-CMAC"
	case ntp.AES128:
		return "AES-128-CMAC"
	}
	return string(t)
}

func cliStatus(path string) error {
	c, err := loadCfg(path)
	if err != nil {
		return err
	}
	fmt.Printf("Config:  %s\nServer:  %s\nDevice:  %s (%s)\n", path, c.Server, c.Name, c.ID)
	if c.Key == nil {
		if _, err := pollStatus(c); err != nil {
			fmt.Println("Status:  (cannot reach server:", err, ")")
		}
	} else if what, err := checkin(c, newReport("cli", false, nil, time.Time{}, "")); err != nil {
		fmt.Println("Check-in:", err)
	} else if what == "rekeyed" {
		fmt.Println("Check-in: received a new key from the server")
	}
	_ = saveCfg(path, c)
	fmt.Println("Status: ", statusText(c.Status))
	if c.Key != nil {
		fmt.Printf("Key:     %d, %s, issued %s\nNTP:     %s\n", c.Key.ID, keyAlg(c.Key.Type), c.Key.Issued.Local().Format("2006-01-02 15:04"), ntpAddr(c))
	}
	return nil
}

func cliQuery(c *Config, n int) (*ntp.Result, error) {
	best, err := bestOf(c, n)
	if err != nil {
		return nil, err
	}
	fmt.Printf("Server:  %s  (stratum %d, ref %s, authenticated %s)\n", best.Server, best.Stratum, best.RefIDText(), keyAlg(c.Key.Type))
	fmt.Printf("Time:    %s\n", best.ServerTime.Local().Format("2006-01-02 15:04:05.000 MST"))
	fmt.Printf("Offset:  %+.3f ms  (your clock is %s)\n", ms(best.Offset), aheadBehind(best.Offset))
	fmt.Printf("Delay:   %.3f ms\n", ms(best.Delay))
	if best.Leap == ntp.LeapUnsync {
		fmt.Println("Warning: server says it is NOT synchronized")
	}
	return best, nil
}

func aheadBehind(off time.Duration) string {
	if off > 0 {
		return fmt.Sprintf("%.3f ms behind", ms(off))
	}
	return fmt.Sprintf("%.3f ms ahead", ms(-off))
}

func cliSync(c *Config, threshold time.Duration) error {
	r, err := cliQuery(c, 4)
	if err != nil {
		return err
	}
	if r.Leap == ntp.LeapUnsync {
		return errors.New("server unsynchronized; not touching the clock")
	}
	if r.Offset < threshold && r.Offset > -threshold {
		return nil
	}
	if err := setClock(r.Offset); err != nil {
		return fmt.Errorf("setting clock failed (run as admin/root): %w", err)
	}
	fmt.Printf("Clock adjusted by %+.3f ms\n", ms(r.Offset))
	return nil
}

func cliRun(path string, c *Config, set bool, iv, thr time.Duration) error {
	var last *ntp.Result
	var lastAt time.Time
	var disc *discipline
	lastErr := ""
	_ = thr // kept for compatibility; small offsets are slewed now
	for {
		stamp := time.Now().Format(time.RFC3339)
		if c.Key == nil {
			return errors.New(statusText(c.Status) + " — nothing to do")
		}
		switch what, err := checkin(c, newReport("cli", set, last, lastAt, lastErr)); {
		case err != nil:
			fmt.Fprintln(os.Stderr, stamp, "check-in:", err)
		case what == "blocked":
			_ = saveCfg(path, c)
			return errors.New("registration blocked by the server admin — key deleted")
		case what == "rekeyed":
			_ = saveCfg(path, c)
			fmt.Println(stamp, "received a new key from the server:", c.Key.ID)
		}
		r, err := cliQuery(c, 4)
		lastErr = ""
		if err != nil {
			lastErr = err.Error()
			fmt.Fprintln(os.Stderr, stamp, "error:", err)
		} else {
			last, lastAt = r, time.Now()
			if set && r.Leap != ntp.LeapUnsync {
				if disc == nil {
					disc = newDiscipline(filepath.Join(filepath.Dir(path), "drift.txt"))
				}
				if what, err := disc.update(r.Offset, r.Delay); err != nil {
					lastErr = "setting clock: " + err.Error()
					fmt.Fprintln(os.Stderr, stamp, lastErr)
				} else if what != "" {
					fmt.Println(stamp, disc.Status)
					if what == "stepped" {
						r.Offset = 0
					}
				}
			}
		}
		time.Sleep(iv)
	}
}
