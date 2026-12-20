package web

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteFileNoFollow(t *testing.T) {
	d := t.TempDir()
	victim := filepath.Join(d, "victim")
	os.WriteFile(victim, []byte("secret"), 0o600)
	dir := filepath.Join(d, "updates")
	os.Mkdir(dir, 0o755)
	// planted links: the final name and the temp name both point at the victim
	os.Symlink(victim, filepath.Join(dir, "status.json"))
	os.Symlink(victim, filepath.Join(dir, ".status.json.tmp"))
	if err := WriteFileNoFollow(dir, "status.json", []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "secret" {
		t.Fatalf("victim overwritten: %q", b)
	}
	if fi, _ := os.Lstat(filepath.Join(dir, "status.json")); fi.Mode()&os.ModeSymlink != 0 {
		t.Fatal("status.json is still a link")
	}
	// the folder itself replaced by a link: refused
	os.RemoveAll(dir)
	os.Symlink(d, dir)
	if err := WriteFileNoFollow(dir, "x", []byte("1"), 0o644); err == nil {
		t.Fatal("wrote through a linked folder")
	}
	if err := ensurePlainDir(dir); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Lstat(dir); !fi.IsDir() {
		t.Fatal("link not replaced by a folder")
	}
}
