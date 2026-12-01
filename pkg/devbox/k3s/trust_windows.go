//go:build windows

package k3s

import "errors"

func checkRootOwned(string) error {
	return errors.New("k3s devices run on Linux")
}
