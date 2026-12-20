package update

import (
	"archive/tar"
	"compress/gzip"
	"crypto/ed25519"
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewer(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{{"v0.5.0", "v0.4.0", true}, {"v0.4.1", "v0.4.0-2-gabc", true}, {"v0.4.0", "v0.4.0", false},
		{"v0.3.9", "v0.4.0", false}, {"v1.0.0", "dev", true}, {"junk", "v0.1.0", false}, {"v0.10.0", "v0.9.9", true}}
	for _, c := range cases {
		if Newer(c.a, c.b) != c.want {
			t.Errorf("Newer(%s,%s) != %v", c.a, c.b, c.want)
		}
	}
}

func packWith(t *testing.T, priv ed25519.PrivateKey) string {
	dir := t.TempDir()
	bin := filepath.Join(dir, "advntpd-linux-amd64")
	os.WriteFile(bin, []byte("binary"), 0o755)
	out := filepath.Join(dir, "u.advntp")
	if err := Pack(priv, "v9.9.9", true, "notes", []string{bin}, out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSignedRoundTrip(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	old := signingPub
	signingPub = base64.StdEncoding.EncodeToString(pub)
	defer func() { signingPub = old }()

	f := packWith(t, priv)
	ex := t.TempDir()
	m, err := Open(f, ex)
	if err != nil || m.Version != "v9.9.9" || !m.Reboot {
		t.Fatalf("open: %v %+v", err, m)
	}
	if b, _ := os.ReadFile(filepath.Join(ex, "advntpd-linux-amd64")); string(b) != "binary" {
		t.Fatal("extracted content wrong")
	}

	// signed with a different key -> refused
	_, other, _ := ed25519.GenerateKey(nil)
	if _, err := Open(packWith(t, other), ""); err == nil || !strings.Contains(err.Error(), "signature") {
		t.Fatalf("foreign key accepted: %v", err)
	}

	// tamper with the binary inside -> refused
	tampered := filepath.Join(t.TempDir(), "t.advntp")
	in, _ := os.Open(f)
	gr, _ := gzip.NewReader(in)
	tr := tar.NewReader(gr)
	o, _ := os.Create(tampered)
	gw := gzip.NewWriter(o)
	tw := tar.NewWriter(gw)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		b, _ := io.ReadAll(tr)
		if h.Name == "advntpd-linux-amd64" {
			b = []byte("evil!!")
		}
		h.Size = int64(len(b))
		tw.WriteHeader(h)
		tw.Write(b)
	}
	tw.Close()
	gw.Close()
	o.Close()
	if _, err := Open(tampered, ""); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("tampered file accepted: %v", err)
	}
}
