package provider

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGCPPreflightsBeforeBucketSetup(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	// Stop at SDK initialization without using developer credentials or GCP.
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(dir, "missing-credentials.json"))
	setup := gcpSetup{}
	values := map[string]string{
		"cluster": "demo", "project": "test-project", "region": "europe-west1",
	}
	err := setup.Preflights(t.Context(), values)
	if err == nil || !strings.Contains(err.Error(), "failed to initialize google sdk") {
		t.Fatalf("expected the GCP credential check before bucket setup, got %v", err)
	}
	if _, err := os.Stat("workspace.yaml"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("preflights must not write a workspace: %v", err)
	}
}

func TestGCPPreflightsRequireProject(t *testing.T) {
	err := (gcpSetup{}).Preflights(t.Context(), map[string]string{"project": "  "})
	if err == nil || !strings.Contains(err.Error(), "GCP project is required") {
		t.Fatalf("expected a missing project error, got %v", err)
	}
}
