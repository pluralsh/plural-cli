package wkspace

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCheckWorkspace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX executables")
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("requires git")
	}
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	if err := os.Symlink(git, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	if err := CheckWorkspace(t.Context(), false, false); err == nil || !strings.Contains(err.Error(), "terraform") {
		t.Fatalf("full setup needs Terraform: %v", err)
	}
	if err := CheckWorkspace(t.Context(), true, false); err == nil || !strings.Contains(err.Error(), "not in a git repository") {
		t.Fatalf("dry run needs an existing repository, not Terraform: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bin, "terraform"), []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := CheckWorkspace(t.Context(), false, false); err != nil {
		t.Fatalf("interactive setup can create a repo later: %v", err)
	}
	if err := exec.Command(git, "init", "-q").Run(); err != nil {
		t.Fatal(err)
	}
	if err := CheckWorkspace(t.Context(), true, true); err == nil || !strings.Contains(err.Error(), "initial commit") {
		t.Fatalf("missing initial commit: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := CheckWorkspace(ctx, false, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled workspace check: %v", err)
	}
}
