package console_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/kube/fake"
	"helm.sh/helm/v3/pkg/storage"
	"helm.sh/helm/v3/pkg/storage/driver"

	"github.com/pluralsh/plural-cli/pkg/console"
)

func TestAgentInstallerRequiresApprovalForExistingRelease(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Chart.yaml"), []byte("apiVersion: v2\nname: test-agent\nversion: 1.0.0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	mem := driver.NewMemory()
	mem.SetNamespace(console.OperatorNamespace)
	cfg := &action.Configuration{
		Releases:     storage.Init(mem),
		KubeClient:   &fake.PrintingKubeClient{Out: io.Discard},
		Capabilities: chartutil.DefaultCapabilities.Copy(),
		Log:          func(string, ...interface{}) {},
	}
	installer := console.AgentInstaller{Config: cfg}
	install := func() error {
		return installer.Install("https://console.example.test", "test-token", console.OperatorNamespace, "", dir, "mgmt", nil)
	}
	if err := install(); err != nil {
		t.Fatal(err)
	}
	if err := install(); !errors.Is(err, console.ErrOperatorExists) {
		t.Fatalf("expected replacement confirmation, got %v", err)
	}
	rel, err := cfg.Releases.Last(console.ReleaseName)
	if err != nil || rel.Version != 1 || rel.Config["clusterId"] != "mgmt" {
		t.Fatalf("expected original management cluster release, err=%v", err)
	}
	installer.AllowUpgrade = true
	if err := install(); err != nil {
		t.Fatal(err)
	}
	if rel, err = cfg.Releases.Last(console.ReleaseName); err != nil || rel.Version != 2 {
		t.Fatalf("expected approved upgrade, err=%v", err)
	}
}
