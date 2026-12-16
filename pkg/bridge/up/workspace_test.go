package up

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pluralsh/plural-cli/pkg/api"
	"github.com/pluralsh/plural-cli/pkg/common"
	"github.com/pluralsh/plural-cli/pkg/manifest"
	"github.com/pluralsh/plural-cli/pkg/utils/git"
)

func TestNewWorkspaceStagesOnlyRepositoryFiles(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("HOME", dir)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run := func(args ...string) string {
		t.Helper()
		out, err := git.GitRaw(args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	run("init", "--quiet")
	write := func(name string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// SCM setup writes the credentials before the wizard flushes the manifest.
	write("context.yaml")
	if err := FlushWorkspace(t.Context(), FlushInput{
		ProviderID: api.ProviderAWS, BucketPrefix: "demo",
		Values: map[string]string{"cluster": "demo", "region": "us-east-2"},
	}); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(".gitignore"); err != nil || string(data) != common.Gitignore {
		t.Fatalf("new workspace must use the CLI ignore rules: %v", err)
	}
	for _, path := range []string{
		"terraform/mgmt/.terraform/providers/registry.terraform.io/hashicorp/aws/provider",
		"terraform/mgmt/.terraform/terraform.tfstate", "terraform/apps/terraform.tfstate.backup",
		"temp/helm/runtime.yaml", "plural-up-deploy-20261216-122209.log", "plural-up-generate-20261216-122200.log",
		"terraform/mgmt/provider.tf",
	} {
		write(path)
	}
	if err := checkWorkspaceFiles(dir); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	if files := run("ls-files"); files != ".gitignore\nterraform/mgmt/provider.tf\nworkspace.yaml" {
		t.Fatalf("unexpected staged files:\n%s", files)
	}
	// Ignore rules alone cannot protect a file already tracked after a failed push.
	run("add", "-f", "context.yaml")
	if err := checkWorkspaceFiles(dir); err == nil || !strings.Contains(err.Error(), "context.yaml") {
		t.Fatalf("expected a refusal to publish a tracked credential file, got %v", err)
	}
}

func TestWorkspaceWithCustomIgnoreDetectsUnprotectedProviders(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("HOME", dir)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	if _, err := git.GitRaw("init", "--quiet"); err != nil {
		t.Fatal(err)
	}
	const custom = "local-notes/"
	if err := os.WriteFile(".gitignore", []byte(custom), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := ensureWorkspaceIgnore(); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{"plural-up-generate-20261216-122200.log", "plural-up-deploy-20261216-122209.log", "local-notes/draft"} {
		if _, err := git.GitRaw("check-ignore", "--quiet", file); err != nil {
			t.Fatalf("%s is not ignored: %v", file, err)
		}
	}
	if err := os.MkdirAll("terraform/mgmt/.terraform/providers", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("terraform/mgmt/.terraform/providers/aws", []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkWorkspaceFiles(dir); err == nil || !strings.Contains(err.Error(), ".terraform") {
		t.Fatalf("expected the unprotected provider to block the push, got %v", err)
	}
	if data, err := os.ReadFile(".gitignore"); err != nil || string(data) != custom+"\nplural-up-*.log\n" {
		t.Fatalf("expected the custom rules and one log pattern, got %q: %v", data, err)
	}
}

func TestHasWorkspace(t *testing.T) {
	dir := t.TempDir()
	prev, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(prev) })

	if HasWorkspace() {
		t.Fatal("expected no workspace")
	}
	pm := &manifest.ProjectManifest{Cluster: "demo", Provider: api.ProviderAWS, Region: "us-east-2"}
	if err := pm.Write(filepath.Join(dir, "workspace.yaml")); err != nil {
		t.Fatal(err)
	}
	if !HasWorkspace() {
		t.Fatal("expected workspace present")
	}
	ws, err := LoadExistingWorkspace()
	if err != nil {
		t.Fatal(err)
	}
	if ws.Cluster != "demo" || ws.ProviderID != api.ProviderAWS {
		t.Fatalf("ws = %#v", ws)
	}
}

func TestLoadExistingWorkspaceAppDomain(t *testing.T) {
	dir := t.TempDir()
	prev, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(prev) })

	pm := &manifest.ProjectManifest{
		Cluster:             "demo",
		Provider:            api.ProviderAWS,
		Region:              "us-east-2",
		AppDomain:           "apps.example.com",
		AppDomainConfigured: true,
	}
	if err := pm.Write(filepath.Join(dir, "workspace.yaml")); err != nil {
		t.Fatal(err)
	}
	ws, err := LoadExistingWorkspace()
	if err != nil {
		t.Fatal(err)
	}
	if ws.AppDomain != "apps.example.com" || !ws.AppDomainConfigured {
		t.Fatalf("ws = %#v", ws)
	}
}

func TestPersistAppDomain(t *testing.T) {
	dir := t.TempDir()
	prev, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(prev) })

	pm := &manifest.ProjectManifest{Cluster: "demo", Provider: api.ProviderAWS, Region: "us-east-2"}
	if err := pm.Write(filepath.Join(dir, "workspace.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := PersistAppDomain(""); err != nil {
		t.Fatal(err)
	}
	loaded, err := manifest.ReadProject(filepath.Join(dir, "workspace.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.AppDomainConfigured {
		t.Fatal("expected AppDomainConfigured")
	}
}
