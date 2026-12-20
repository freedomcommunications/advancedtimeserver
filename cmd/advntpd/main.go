// advntpd: an NTP server that only gives time to approved clients.
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/you/advntp/internal/server"
	"github.com/you/advntp/internal/store"
	"github.com/you/advntp/internal/timesource"
	"github.com/you/advntp/internal/web"
)

// version is overridden at build time: -ldflags "-X main.version=v1.0.0"
var version = "1.1.0"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "apply-update" {
		applyUpdate(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "setup-version" { // used by the installer
		fmt.Println(setupVersion)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "apply-gps" {
		applyGPS(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "has-admin" { // used by the installer
		fs := flag.NewFlagSet("has-admin", flag.ExitOnError)
		dataDir := fs.String("data", "/var/lib/advntp", "data directory")
		_ = fs.Parse(os.Args[2:])
		st, err := store.Open(*dataDir)
		if err != nil || !st.HasAdmin() {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "set-admin" {
		setAdmin(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && (os.Args[1] == "version" || os.Args[1] == "-version") {
		fmt.Println("advntpd", version)
		return
	}

	dataDir := flag.String("data", "/var/lib/advntp", "data directory (state, TLS cert)")
	ntpAddr := flag.String("ntp", ":123", "NTP UDP listen address")
	webAddr := flag.String("web", ":8443", "web/API listen address")
	plain := flag.Bool("plain-http", false, "serve web over plain HTTP instead of HTTPS (not recommended: keys are sent at approval)")
	certF := flag.String("cert", "", "TLS certificate (default: auto self-signed in data dir)")
	keyF := flag.String("key", "", "TLS key")
	flag.Parse()

	st, err := store.Open(*dataDir)
	if err != nil {
		log.Fatalf("open store: %v", err)
	}
	if !st.HasAdmin() {
		pw := store.RandHex(8)
		if err := st.SetAdmin("admin", pw); err != nil {
			log.Fatal(err)
		}
		log.Printf("==============================================================")
		log.Printf(" First start: admin login created")
		log.Printf("   username: admin")
		log.Printf("   password: %s", pw)
		log.Printf(" Change it in the admin page (Account tab)")
		log.Printf("==============================================================")
	}

	log.Printf("advntpd %s starting", version)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	clock := timesource.New(st)
	go clock.Run(ctx)

	ns := server.New(st, clock)
	go func() {
		if err := ns.ListenAndServe(*ntpAddr); err != nil {
			log.Fatalf("ntp: %v (port 123 needs root or CAP_NET_BIND_SERVICE; is chrony/ntpd already using it?)", err)
		}
	}()

	_, portStr, _ := net.SplitHostPort(*ntpAddr)
	port, _ := strconv.Atoi(portStr)
	web.Version = version
	web.DataDir = *dataDir
	requestSystemSetup(*dataDir)
	w := web.New(st, clock, ns, port)
	srv := &http.Server{Addr: *webAddr, Handler: w.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       10 * time.Minute, // room for a 200 MB update upload on a slow link
		WriteTimeout:      10 * time.Minute, // and for clients downloading one
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10}
	go func() {
		var err error
		if *plain {
			log.Printf("web: http://%s", *webAddr)
			err = srv.ListenAndServe()
		} else {
			c, k := *certF, *keyF
			if c == "" {
				c, k, err = web.EnsureSelfSigned(*dataDir)
				if err != nil {
					log.Fatalf("tls: %v", err)
				}
			}
			log.Printf("web: https://%s  (cert SHA-256 %s)", *webAddr, web.Fingerprint(c, k))
			err = srv.ListenAndServeTLS(c, k)
		}
		if err != nil && err != http.ErrServerClosed {
			log.Fatalf("web: %v", err)
		}
	}()

	<-ctx.Done()
	log.Printf("shutting down")
	sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = srv.Shutdown(sctx)
	_ = st.Save()
}

func setAdmin(args []string) {
	fs := flag.NewFlagSet("set-admin", flag.ExitOnError)
	dataDir := fs.String("data", "/var/lib/advntp", "data directory")
	user := fs.String("user", "admin", "admin username")
	fromStdin := fs.Bool("password-stdin", false, "read the new password from one line of stdin (for scripts)")
	_ = fs.Parse(args)
	st, err := store.Open(*dataDir)
	if err != nil {
		log.Fatal(err)
	}
	var pw string
	if *fromStdin {
		line, _ := stdin.ReadString('\n')
		pw = strings.TrimRight(line, "\r\n")
	} else {
		pw = prompt("New password: ")
		if pw != prompt("Repeat password: ") {
			log.Fatal("passwords do not match")
		}
	}
	if err := st.SetAdmin(*user, pw); err != nil {
		log.Fatal(err)
	}
	fmt.Println("admin credentials updated")
}

var stdin = bufio.NewReader(os.Stdin)

func prompt(label string) string {
	fmt.Fprint(os.Stderr, label)
	_ = exec.Command("stty", "-F", "/dev/tty", "-echo").Run()
	line, _ := stdin.ReadString('\n')
	_ = exec.Command("stty", "-F", "/dev/tty", "echo").Run()
	fmt.Fprintln(os.Stderr)
	return strings.TrimRight(line, "\r\n")
}
