package state_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pluralsh/plural-cli/pkg/devbox/state"
)

func TestLoadMissing(t *testing.T) {
	s, err := state.LoadFrom(filepath.Join(t.TempDir(), "devbox.yml"))
	require.NoError(t, err)
	assert.Nil(t, s)
}

func TestSaveAndLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "devbox.yml")
	s := &state.State{
		Mode:          state.ModeK3s,
		ConsoleURL:    "https://console.example.com",
		Kubeconfig:    "/home/me/.plural/devbox-kubeconfig",
		KubeSystemUID: "uid",
		K3s:           &state.K3s{Unit: "plural-devbox-k3s.service", Version: "v1.37.2+k3s1"},
		Project:       &state.Project{ID: "p1", Name: "devbox-orin-abc123", Created: true},
	}
	s.SetRunner(state.Runner{Name: "default", SandboxClass: "gvisor", WorkerMemory: "4Gi"})
	require.NoError(t, s.SaveTo(path))
	assert.False(t, s.CreatedAt.IsZero())

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	_, err = os.Stat(path + ".tmp")
	assert.ErrorIs(t, err, os.ErrNotExist)

	loaded, err := state.LoadFrom(path)
	require.NoError(t, err)
	assert.Equal(t, state.Version, loaded.Version)
	assert.Equal(t, s.Project, loaded.Project)
	assert.Equal(t, "gvisor", loaded.Runner("default").SandboxClass)
	assert.Equal(t, s.CreatedAt.Unix(), loaded.CreatedAt.Unix())
}

func TestLoadRefusesNewerVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devbox.yml")
	require.NoError(t, os.WriteFile(path, []byte("version: 99\nmode: k3s\n"), 0o600))
	_, err := state.LoadFrom(path)
	assert.ErrorContains(t, err, "newer plural CLI")
}

func TestLoadRejectsUnknownFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devbox.yml")
	require.NoError(t, os.WriteFile(path, []byte("version: 1\ntoken: oops\n"), 0o600))
	_, err := state.LoadFrom(path)
	assert.Error(t, err)
}

func TestRunners(t *testing.T) {
	s := &state.State{}
	s.SetRunner(state.Runner{Name: "default", MaxInstances: 1})
	s.SetRunner(state.Runner{Name: "gpu", MaxInstances: 2})
	s.SetRunner(state.Runner{Name: "default", MaxInstances: 3})
	require.Len(t, s.Runners, 2)
	assert.Equal(t, int32(3), s.Runner("default").MaxInstances)

	s.RemoveRunner("default")
	require.Len(t, s.Runners, 1)
	assert.Nil(t, s.Runner("default"))
	assert.NotNil(t, s.Runner("gpu"))
}

func TestLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devbox.lock")
	release, err := state.LockAt(path)
	require.NoError(t, err)

	_, err = state.LockAt(path)
	assert.ErrorContains(t, err, "another plural devbox command is running")

	release()
	again, err := state.LockAt(path)
	require.NoError(t, err)
	again()
}
