//go:build !windows

package k3s

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// checkRootOwned refuses a binary root would run that a non-root user could change: the file and every directory
// above it must be owned by root and not writable by group or others. Otherwise anything running as the user could
// swap the binary the CLI's unit starts as root on every restart.
func checkRootOwned(path string) error {
	for p := path; ; p = filepath.Dir(p) {
		info, err := os.Stat(p)
		if err != nil {
			return err
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return fmt.Errorf("can't read the owner of %s", p)
		}
		if st.Uid != 0 {
			return fmt.Errorf("%s is owned by uid %d, not root", p, st.Uid)
		}
		stickyDir := info.IsDir() && info.Mode()&os.ModeSticky != 0
		if info.Mode().Perm()&0o022 != 0 && !stickyDir {
			return fmt.Errorf("%s is writable by group or others (%s)", p, info.Mode().Perm())
		}
		if p == "/" || p == filepath.Dir(p) {
			return nil
		}
	}
}
