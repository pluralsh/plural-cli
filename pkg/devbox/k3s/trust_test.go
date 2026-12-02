//go:build !windows

package k3s

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckRootOwned(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("files a root test creates are root-owned")
	}
	// A system binary: root-owned all the way up.
	assert.NoError(t, checkRootOwned("/bin/sh"))

	// Anything in the user's own directories isn't.
	path := filepath.Join(t.TempDir(), "k3s")
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755))
	assert.ErrorContains(t, checkRootOwned(path), "not root")
}

func TestSafePath(t *testing.T) {
	assert.True(t, safePath.MatchString("/usr/local/bin/k3s"))
	assert.True(t, safePath.MatchString("/opt/k3s-1.37.2+k3s1/bin/k3s"))
	assert.False(t, safePath.MatchString("/opt/my k3s/k3s"))
	assert.False(t, safePath.MatchString("/opt/k3s%n"))
	assert.False(t, safePath.MatchString("relative/k3s"))
}

func TestOwnerOf(t *testing.T) {
	uid, ok := ownerOf(RenderUnit("/usr/local/bin/k3s", 1000))
	assert.True(t, ok)
	assert.Equal(t, 1000, uid)

	_, ok = ownerOf("[Unit]\nDescription=k3s\n")
	assert.False(t, ok)
}

func TestIsShim(t *testing.T) {
	assert.True(t, isShim(DataDir+"/data/abc123/bin/containerd-shim-runc-v2"))
	assert.False(t, isShim("/var/lib/rancher/k3s/data/abc123/bin/containerd-shim-runc-v2"))
	assert.False(t, isShim(DataDir+"/data/abc123/bin/containerd"))
	assert.False(t, isShim(DataDir+"/data/bin/containerd-shim-runc-v2"))
}
