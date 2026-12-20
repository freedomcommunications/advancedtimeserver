// advntp-release: makes the release signing key and signed server update
// files. Run on your own machine; keep the private key out of git.
//
//	go run ./cmd/advntp-release keygen -out release/signing/advntp-update-signing.key
//	go run ./cmd/advntp-release pack -key KEY -version v0.5.0 [-reboot] -out FILE bin/advntpd-linux-*
//	go run ./cmd/advntp-release pack -client -key KEY -version v0.5.0 -out FILE bin/advntp-client-linux-* bin/advntp-client-windows-*
//	go run ./cmd/advntp-release verify FILE
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/you/advntp/internal/update"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: advntp-release keygen|pack|verify ...")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "keygen":
		fs := flag.NewFlagSet("keygen", flag.ExitOnError)
		out := fs.String("out", "release/signing/advntp-update-signing.key", "private key file to create")
		pubOut := fs.String("pub", "internal/update/signing.pub", "public key file (built into the server)")
		_ = fs.Parse(os.Args[2:])
		if _, e := os.Stat(*out); e == nil {
			err = fmt.Errorf("%s already exists — not overwriting your release key", *out)
			break
		}
		priv, pub, e := update.GenerateKey()
		if e != nil {
			err = e
			break
		}
		_ = os.MkdirAll(filepath.Dir(*out), 0o700)
		if err = os.WriteFile(*out, []byte(priv+"\n"), 0o600); err == nil {
			err = os.WriteFile(*pubOut, []byte(pub+"\n"), 0o644)
		}
		if err == nil {
			fmt.Printf("private key: %s  (back it up; never commit it)\npublic key:  %s  (commit this)\n", *out, *pubOut)
		}
	case "pack":
		fs := flag.NewFlagSet("pack", flag.ExitOnError)
		key := fs.String("key", "release/signing/advntp-update-signing.key", "private signing key")
		ver := fs.String("version", "", "version, e.g. v0.5.0")
		reboot := fs.Bool("reboot", false, "reboot the server after applying")
		notes := fs.String("notes", "", "release notes shown on the update page")
		out := fs.String("out", "", "output file (.advntp)")
		client := fs.Bool("client", false, "make a client update (advntp-client binaries) instead of a server update")
		_ = fs.Parse(os.Args[2:])
		product, kind := update.Product, "server"
		if *client {
			product, kind = update.ClientProduct, "client"
		}
		priv, e := update.LoadPrivate(*key)
		if e != nil {
			err = e
			break
		}
		if *out == "" {
			*out = "advntp-" + kind + "-update-" + strings.TrimPrefix(*ver, "") + ".advntp"
		}
		if err = update.PackProduct(priv, product, *ver, *reboot, *notes, fs.Args(), *out); err == nil {
			fmt.Println("signed update:", *out)
		}
	case "verify":
		m, e := update.Open(os.Args[2], "")
		if e != nil {
			m, e = update.OpenProduct(os.Args[2], "", update.ClientProduct)
		}
		if e != nil {
			err = e
			break
		}
		fmt.Printf("OK: %s %s, reboot=%v, files=%d\n", m.Product, m.Version, m.Reboot, len(m.Files))
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}
