package config

import (
	"os"
	"path/filepath"
)

const (
	secretDirMode  os.FileMode = 0o700
	secretFileMode os.FileMode = 0o600
)

// WriteSecret writes a file holding credentials, readable only by the current user.  Writing to an existing file keeps its
// mode, so that's tightened first, before the new contents are in it.  Its directory is created if it's missing.
func WriteSecret(path string, contents []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), secretDirMode); err != nil {
		return err
	}
	if err := os.Chmod(path, secretFileMode); err != nil && !os.IsNotExist(err) {
		return err
	}
	return os.WriteFile(path, contents, secretFileMode)
}

// SecureDir takes away everyone else's access to ~/.plural and the files in it, as earlier versions of the cli let any
// user of the machine read them.  It's best effort: the directory can be a read-only mount, for one.
func SecureDir() {
	dir, err := PluralDir()
	if err != nil {
		return
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return
	}

	restrict(dir)
	for _, d := range []string{dir, filepath.Join(dir, "keybackups")} {
		entries, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			restrict(filepath.Join(d, entry.Name()))
		}
	}
}

// restrict drops the group's and others' permissions, leaving the owner's as they are
func restrict(path string) {
	info, err := os.Stat(path)
	if err != nil || (!info.IsDir() && !info.Mode().IsRegular()) {
		return
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		_ = os.Chmod(path, perm&0o700)
	}
}
