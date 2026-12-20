package web

import (
	"errors"
	"os"
	"path/filepath"
)

// WriteFileNoFollow writes dir/name by way of a temporary file and a rename,
// without ever following a symbolic link. The data directory belongs to the
// unprivileged service user, so the root helpers (apply-update, apply-gps)
// use this: a symlink planted there can't make root write anywhere else.
func WriteFileNoFollow(dir, name string, data []byte, perm os.FileMode) error {
	if fi, err := os.Lstat(dir); err != nil {
		return err
	} else if !fi.IsDir() {
		return errors.New(dir + " is not a plain directory")
	}
	tmp := filepath.Join(dir, "."+name+".tmp")
	_ = os.Remove(tmp) // removes a link itself, never its target
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|oNoFollow, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, name)) // replaces a link, doesn't follow it
}

// ensurePlainDir makes dir (mode 0755) unless it exists as a real directory;
// a symlink in its place is removed first.
func ensurePlainDir(dir string) error {
	if fi, err := os.Lstat(dir); err == nil {
		if fi.IsDir() {
			return nil
		}
		if err := os.Remove(dir); err != nil {
			return err
		}
	}
	return os.MkdirAll(dir, 0o755)
}
