package main

import (
	"os"
	"path/filepath"
	"runtime"
)

// The project used to be called "ntpauth" (v0.2.x). These helpers carry a
// registration made with the old name over to the new one, so devices don't
// have to register and be approved again.

const legacyName = "ntpauth"

func legacySystemDir() string {
	return filepath.Join(filepath.Dir(systemDir()), legacyName)
}

func legacyUserDir() string {
	d, _ := os.UserConfigDir()
	return filepath.Join(d, legacyName)
}

// migrateLegacyDirs renames old config folders to the new names when the new
// ones don't exist yet. Best effort: failures leave the old folder alone.
func migrateLegacyDirs() {
	move := func(from, to string) {
		if _, err := os.Stat(to); err == nil {
			return
		}
		if _, err := os.Stat(filepath.Join(from, "client.json")); err != nil {
			return
		}
		_ = os.MkdirAll(filepath.Dir(to), 0o755)
		_ = os.Rename(from, to)
	}
	move(legacyUserDir(), userDir())
	if runtime.GOOS == "windows" || isRoot() {
		move(legacySystemDir(), systemDir())
	}
}
