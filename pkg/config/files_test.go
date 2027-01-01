package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

func requireMode(t *testing.T, want os.FileMode, path string) {
	t.Helper()
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, want, info.Mode().Perm(), path)
}

func TestFilesAreOnlyReadableByTheirOwner(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix permissions")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, pluralDir)

	// nothing to secure, and nothing gets created
	SecureDir()
	require.NoDirExists(t, dir)

	conf := Config{Token: "token"}
	require.NoError(t, conf.Flush())
	requireMode(t, 0o700, dir)
	requireMode(t, 0o600, filepath.Join(dir, ConfigName))

	// as earlier versions left them
	backups := filepath.Join(dir, "keybackups")
	require.NoError(t, os.Mkdir(backups, 0o755))
	files := []string{filepath.Join(dir, ConfigName), filepath.Join(dir, "key"), filepath.Join(backups, "key_backup")}
	for _, f := range files {
		require.NoError(t, os.WriteFile(f, []byte("secret"), 0o644))
		require.NoError(t, os.Chmod(f, 0o644))
	}
	require.NoError(t, os.Chmod(dir, 0o755))

	// saving tightens an existing file by itself
	require.NoError(t, conf.Flush())
	requireMode(t, 0o600, files[0])
	requireMode(t, 0o644, files[1])

	SecureDir()
	requireMode(t, 0o700, dir)
	requireMode(t, 0o700, backups)
	for _, f := range files {
		requireMode(t, 0o600, f)
	}
}

func TestSecureDirLeavesLinkTargetsAlone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix permissions")
	}
	home, shared := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, pluralDir)
	require.NoError(t, os.Mkdir(dir, 0o755))

	target := filepath.Join(shared, "backups")
	file := filepath.Join(target, "file")
	require.NoError(t, os.Mkdir(target, 0o755))
	require.NoError(t, os.WriteFile(file, nil, 0o644))
	require.NoError(t, os.Chmod(target, 0o755))
	require.NoError(t, os.Chmod(file, 0o644))
	require.NoError(t, os.Symlink(target, filepath.Join(dir, "ai")))
	require.NoError(t, os.Symlink(target, filepath.Join(dir, "keybackups")))
	require.NoError(t, os.Symlink(file, filepath.Join(dir, "linked.yml")))

	SecureDir()
	requireMode(t, 0o700, dir)
	requireMode(t, 0o755, target)
	requireMode(t, 0o644, file)
}
