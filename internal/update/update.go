// Package update builds and verifies signed update files (.advntp) for the
// server and for clients.
//
// An update file is a gzip'd tar with:
//
//	manifest.json   product, version, reboot flag, notes, SHA-256 of every file
//	manifest.sig    Ed25519 signature of manifest.json (base64)
//	<files>         e.g. advntpd-linux-amd64, advntpd-linux-arm64, advntpd-linux-arm
//
// The server only accepts files signed by the release key whose public half
// is built into it (signing.pub), and only versions newer than itself.
package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Products: a signed manifest names which program the files are for, so a
// server update can't be used as a client update or the other way round.
const (
	Product       = "advntp-server"
	ClientProduct = "advntp-client"
)

// MaxSize bounds an uploaded update file.
const MaxSize = 200 << 20

//go:embed signing.pub
var signingPub string

// PublicKey is the release signing key this build trusts (nil if none).
func PublicKey() ed25519.PublicKey {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(signingPub))
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil
	}
	return b
}

type Manifest struct {
	Product string            `json:"product"`
	Version string            `json:"version"`
	Created time.Time         `json:"created"`
	Reboot  bool              `json:"reboot"`
	Notes   string            `json:"notes"`
	Files   map[string]string `json:"files"` // name -> sha256 hex
}

// ---------- versions ----------

var verRe = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)`)

func parse(v string) ([3]int, bool) {
	m := verRe.FindStringSubmatch(v)
	if m == nil {
		return [3]int{}, false
	}
	var out [3]int
	for i := 0; i < 3; i++ {
		out[i], _ = strconv.Atoi(m[i+1])
	}
	return out, true
}

// Newer reports whether candidate is a strictly higher version than current.
// A current version that isn't a release ("dev") accepts any release.
func Newer(candidate, current string) bool {
	c, ok := parse(candidate)
	if !ok {
		return false
	}
	cur, ok := parse(current)
	if !ok {
		return true
	}
	for i := 0; i < 3; i++ {
		if c[i] != cur[i] {
			return c[i] > cur[i]
		}
	}
	return false
}

// ---------- packing (release machine) ----------

// Pack writes a signed server update file containing the given files.
func Pack(priv ed25519.PrivateKey, version string, reboot bool, notes string, files []string, out string) error {
	return PackProduct(priv, Product, version, reboot, notes, files, out)
}

// PackProduct writes a signed update file for the given product.
func PackProduct(priv ed25519.PrivateKey, product, version string, reboot bool, notes string, files []string, out string) error {
	if _, ok := parse(version); !ok {
		return fmt.Errorf("version %q is not like v1.2.3", version)
	}
	m := Manifest{Product: product, Version: version, Created: time.Now().UTC(), Reboot: reboot, Notes: notes, Files: map[string]string{}}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		m.Files[filepath.Base(f)] = hex.EncodeToString(sum[:])
	}
	mj, _ := json.MarshalIndent(m, "", "  ")
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, mj))

	fh, err := os.Create(out)
	if err != nil {
		return err
	}
	defer fh.Close()
	gz := gzip.NewWriter(fh)
	tw := tar.NewWriter(gz)
	add := func(name string, data []byte, mode int64) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(data)), ModTime: m.Created}); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	if err := add("manifest.json", mj, 0o644); err != nil {
		return err
	}
	if err := add("manifest.sig", []byte(sig), 0o644); err != nil {
		return err
	}
	names := make([]string, 0, len(files))
	for _, f := range files {
		names = append(names, f)
	}
	sort.Strings(names)
	for _, f := range names {
		b, _ := os.ReadFile(f)
		if err := add(filepath.Base(f), b, 0o755); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// ---------- verifying (server) ----------

var safeName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)

// Open verifies an update file against the built-in release key and
// extracts its files into dir (which must be empty or not exist). Nothing
// is extracted unless the signature and every checksum are valid.
func Open(path, dir string) (*Manifest, error) { return OpenProduct(path, dir, Product) }

// OpenProduct is Open for a given product (Product or ClientProduct).
func OpenProduct(path, dir, product string) (*Manifest, error) {
	pub := PublicKey()
	if pub == nil {
		return nil, errors.New("this server build has no update signing key — update it with git (advntp-update) instead")
	}
	fh, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	gz, err := gzip.NewReader(io.LimitReader(fh, MaxSize))
	if err != nil {
		return nil, errors.New("not an update file")
	}
	tr := tar.NewReader(gz)
	var mj, sig []byte
	data := map[string][]byte{}
	var total int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errors.New("damaged update file")
		}
		if h.Typeflag != tar.TypeReg || !safeName.MatchString(h.Name) {
			return nil, fmt.Errorf("unexpected entry %q in update file", h.Name)
		}
		total += h.Size
		if total > 3*MaxSize {
			return nil, errors.New("update file too large")
		}
		b, err := io.ReadAll(io.LimitReader(tr, MaxSize))
		if err != nil {
			return nil, err
		}
		switch h.Name {
		case "manifest.json":
			mj = b
		case "manifest.sig":
			sig = b
		default:
			data[h.Name] = b
		}
	}
	if mj == nil || sig == nil {
		return nil, errors.New("not an update file (no manifest)")
	}
	sb, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sig)))
	if err != nil || !ed25519.Verify(pub, mj, sb) {
		return nil, errors.New("signature check FAILED — this update was not made with your release key; refusing it")
	}
	var m Manifest
	if err := json.Unmarshal(mj, &m); err != nil || m.Product != product {
		if m.Product == Product {
			return nil, errors.New("this is a server update file — install it under Server updates")
		}
		if m.Product == ClientProduct {
			return nil, errors.New("this is a client update file — use Client updates")
		}
		return nil, errors.New("update is for a different product")
	}
	if len(m.Files) == 0 || len(m.Files) != len(data) {
		return nil, errors.New("update file contents don't match its manifest")
	}
	for name, want := range m.Files {
		b, ok := data[name]
		sum := sha256.Sum256(b)
		if !ok || hex.EncodeToString(sum[:]) != want {
			return nil, fmt.Errorf("checksum mismatch for %s", name)
		}
	}
	if dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		for name, b := range data {
			if err := os.WriteFile(filepath.Join(dir, name), b, 0o755); err != nil {
				return nil, err
			}
		}
	}
	return &m, nil
}

// GenerateKey makes a new release signing key pair (base64 private seed, base64 public).
func GenerateKey() (priv, pub string, err error) {
	p, s, err := ed25519.GenerateKey(nil)
	if err != nil {
		return "", "", err
	}
	return base64.StdEncoding.EncodeToString(s.Seed()), base64.StdEncoding.EncodeToString(p), nil
}

// LoadPrivate reads a key written by GenerateKey.
func LoadPrivate(path string) (ed25519.PrivateKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	seed, err := base64.StdEncoding.DecodeString(string(bytes.TrimSpace(b)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("not a release signing key")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}
