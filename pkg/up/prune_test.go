package up

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pluralsh/plural-cli/pkg/manifest"
)

func TestPruneCompletedRerun(t *testing.T) {
	t.Chdir(t.TempDir())
	// A completed run needs neither Terraform nor another Git push.
	t.Setenv("PATH", t.TempDir())
	for _, path := range []string{
		"terraform/mgmt/console.tf",
		"terraform/mgmt/config_secrets.tf",
		"terraform/mgmt/mgmt.tf",
		"terraform/apps/provider.tf",
		"terraform/apps/cd.tf",
		"temp/helm/runtime.yaml",
		"context.yaml",
	} {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
		require.NoError(t, os.WriteFile(path, nil, 0600))
	}

	c := Context{Manifest: &manifest.ProjectManifest{Checkpoint: "prune:mgmt"}}
	require.NoError(t, c.Prune())
	require.NoFileExists(t, "terraform/mgmt/console.tf")
	require.NoFileExists(t, "terraform/mgmt/config_secrets.tf")
	require.NoDirExists(t, "terraform/apps")
	require.NoDirExists(t, "temp")
	require.NoFileExists(t, "context.yaml")
	require.NoError(t, c.Prune())
	require.FileExists(t, "terraform/mgmt/mgmt.tf")
	require.Equal(t, "prune:mgmt", c.Manifest.Checkpoint)
}

func TestPruneTargets(t *testing.T) {
	bootstrap := []string{
		"null_resource.console",
		"helm_release.certmanager",
		"helm_release.flux",
		"helm_release.runtime",
		"helm_release.console",
		"kubernetes_namespace.infra",
		"kubernetes_secret.runtime_config",
		"kubernetes_secret.console_config",
	}
	const other = "module.mgmt.helm_release.console\nhelm_release.console_extra\ndata.kubernetes_secret.console_config\n"
	for _, tt := range []struct {
		name          string
		byok          bool
		present, want []string
	}{
		{"fresh", false, bootstrap, bootstrap},
		{"interrupted after flux", false, bootstrap[3:], bootstrap[3:]},
		{"already clean", false, nil, nil},
		{"BYOK", true, bootstrap, bootstrap[:5]},
		{"BYOK without prerequisites", true, bootstrap[3:], bootstrap[3:5]},
		{"indexed", false, []string{"helm_release.flux[0]"}, []string{"helm_release.flux[0]"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			state := other + strings.Join(tt.present, "\r\n")
			require.ElementsMatch(t, tt.want, pruneTargets(state, tt.byok))
		})
	}
}

func TestPruneState(t *testing.T) {
	if _, err := exec.LookPath("terraform"); err != nil {
		t.Skip("Terraform is not installed")
	}
	t.Setenv("CHECKPOINT_DISABLE", "1")
	t.Setenv("TF_WORKSPACE", "default")
	dir := t.TempDir()
	t.Setenv("TF_DATA_DIR", filepath.Join(dir, ".terraform"))
	for _, name := range []string{"TF_CLI_ARGS", "TF_CLI_ARGS_state_list", "TF_CLI_ARGS_state_rm"} {
		t.Setenv(name, "")
	}
	path := filepath.Join(dir, "terraform.tfstate")
	const state = `{
	  "version":4, "serial":1, "lineage":"11111111-2222-3333-4444-555555555555",
	  "resources":[
	    {"mode":"managed","type":"helm_release","name":"runtime","provider":"provider[\"registry.terraform.io/hashicorp/helm\"]","instances":[{"attributes":{"id":"runtime"}}]},
	    {"mode":"managed","type":"helm_release","name":"console","provider":"provider[\"registry.terraform.io/hashicorp/helm\"]","instances":[{"attributes":{"id":"console"}}]},
	    {"mode":"managed","type":"terraform_data","name":"keep","provider":"provider[\"terraform.io/builtin/terraform\"]","instances":[{"attributes":{"id":"keep"}}]}
	  ]
	}`
	require.NoError(t, os.WriteFile(path, []byte(state), 0600))
	t.Run("removal failure", func(t *testing.T) {
		t.Setenv("TF_CLI_ARGS_state_rm", "-invalid-option")
		require.ErrorContains(t, pruneState(dir, true), "removing bootstrap resources")
	})
	require.NoError(t, pruneState(dir, false))
	clean, err := os.ReadFile(path)
	require.NoError(t, err)
	var result struct{ Serial int }
	require.NoError(t, json.Unmarshal(clean, &result))
	require.Equal(t, 2, result.Serial, "both removals should use one state write")
	require.Contains(t, string(clean), "keep")
	require.NotContains(t, string(clean), "helm_release")

	require.NoError(t, pruneState(dir, false))
	again, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, clean, again)
}

func TestPruneStateListFailure(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	require.ErrorContains(t, pruneState(t.TempDir(), true), "listing bootstrap state")
}
