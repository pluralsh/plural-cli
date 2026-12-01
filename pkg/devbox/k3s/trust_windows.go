//go:build windows

package k3s

import "errors"

func freeBytes(string) (uint64, bool) { return 0, false }

func checkRootOwned(string) error {
	return errors.New("k3s devices run on Linux")
}
