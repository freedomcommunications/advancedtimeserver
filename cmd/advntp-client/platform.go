package main

import (
	"context"
	"net"
	"os"
	"runtime"
	"strings"
	"time"
)

// Settings the Android app passes in (it runs this program as its time
// engine, built for Linux): the real OS name, the phone's name, and the DNS
// servers of the current network (Android has no /etc/resolv.conf).
//
//	ADVNTP_OS=android  ADVNTP_HOSTNAME="Pixel 8"  ADVNTP_DNS=10.10.0.1,1.1.1.1

func osName() string {
	if v := strings.TrimSpace(os.Getenv("ADVNTP_OS")); v != "" {
		return v + "/" + runtime.GOARCH
	}
	return runtime.GOOS + "/" + runtime.GOARCH
}

func hostName() string {
	if v := strings.TrimSpace(os.Getenv("ADVNTP_HOSTNAME")); v != "" {
		return v
	}
	h, _ := os.Hostname()
	return h
}

func init() {
	v := strings.TrimSpace(os.Getenv("ADVNTP_DNS"))
	if v == "" {
		return
	}
	var servers []string
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			if net.ParseIP(s) != nil {
				s = net.JoinHostPort(s, "53")
			}
			servers = append(servers, s)
		}
	}
	if len(servers) == 0 {
		return
	}
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		d := net.Dialer{Timeout: 3 * time.Second}
		var err error
		for _, s := range servers {
			var c net.Conn
			if c, err = d.DialContext(ctx, network, s); err == nil {
				return c, nil
			}
		}
		return nil, err
	}}
}
