package up

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/pluralsh/plural-cli/pkg/utils"
	"github.com/pluralsh/plural-cli/pkg/utils/git"
)

func (c *Context) Prune() error {
	if c.Cloud {
		return c.runCheckpoint(c.Manifest.Checkpoint, "prune:cloud", func() error {
			return c.pruneCloud()
		})
	}

	return c.pruneManagement(false)
}

func (c *Context) pruneManagement(byok bool) error {
	const checkpoint = "prune:mgmt"
	// Generate recreates the bootstrap files even when deployment is complete.
	// Clean them up locally without touching state or pushing another commit.
	if c.Manifest.Checkpoint == checkpoint {
		return removeBootstrapFiles()
	}

	return c.runCheckpoint(c.Manifest.Checkpoint, checkpoint, func() error {
		utils.Highlight("\nCleaning up unneeded resources...\n\n")
		repoRoot, err := git.Root()
		if err != nil {
			return err
		}

		if err := pruneState("./terraform/mgmt", byok); err != nil {
			return err
		}

		if err := removeBootstrapFiles(); err != nil {
			return err
		}

		return git.Sync(repoRoot, "Post-setup resource cleanup", true)
	})
}

func removeBootstrapFiles() error {
	for _, path := range []string{"terraform/mgmt/console.tf", "terraform/mgmt/config_secrets.tf", "context.yaml"} {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if err := os.RemoveAll("temp"); err != nil {
		return err
	}
	return os.RemoveAll("terraform/apps")
}

func (c *Context) pruneCloud() error {
	utils.Highlight("\nCleaning up unneeded resources...\n\n")
	repoRoot, err := git.Root()
	if err != nil {
		return err
	}

	_ = os.RemoveAll("./terraform/apps")

	return git.Sync(repoRoot, "Post-setup resource cleanup", true)
}

// List without filters: Terraform rejects a missing address even on state list.
// A previous attempt can have removed some or all of these resources already.
func pruneState(dir string, byok bool) error {
	cmd := exec.Command("terraform", "state", "list")
	cmd.Dir = dir
	_, cmd.Stderr = commandOutput()
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("listing bootstrap state: %w", err)
	}

	targets := pruneTargets(string(out), byok)
	if len(targets) == 0 {
		return nil
	}

	rm := terraformCmd{dir: dir, cmd: "state", args: append([]string{"rm"}, targets...)}
	if err := rm.run(); err != nil {
		return fmt.Errorf("removing bootstrap resources from state: %w", err)
	}
	return nil
}

func pruneTargets(state string, byok bool) []string {
	resources := []string{
		"null_resource.console",
		"helm_release.certmanager",
		"helm_release.flux",
		"helm_release.runtime",
		"helm_release.console",
	}
	if !byok {
		resources = append(resources, "kubernetes_namespace.infra", "kubernetes_secret.runtime_config", "kubernetes_secret.console_config")
	}

	present := make([]string, 0, len(resources))
	for line := range strings.Lines(state) {
		address := strings.TrimSpace(line)
		resource, _, _ := strings.Cut(address, "[")
		if slices.Contains(resources, resource) {
			present = append(present, address)
		}
	}
	return present
}
