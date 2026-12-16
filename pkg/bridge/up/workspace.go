package up

import (
	"fmt"
	"os"
	"strings"

	"github.com/pluralsh/plural-cli/pkg/api"
	"github.com/pluralsh/plural-cli/pkg/common"
	"github.com/pluralsh/plural-cli/pkg/manifest"
	"github.com/pluralsh/plural-cli/pkg/utils"
	"github.com/pluralsh/plural-cli/pkg/utils/git"
)

// ExistingWorkspace is the subset of workspace.yaml the TUI needs when skipping init.
type ExistingWorkspace struct {
	ProviderID          string
	Cluster             string
	Region              string
	Project             string
	BucketPrefix        string
	PluralDNS           string
	AppDomain           string
	AppDomainConfigured bool
}

// HasWorkspace reports whether ./workspace.yaml (or project-root workspace.yaml) exists.
// Mirrors HandleInitWithProject's early return.
func HasWorkspace() bool {
	return utils.Exists("./workspace.yaml") || utils.Exists(manifest.ProjectManifestPath())
}

// LoadExistingWorkspace reads the project manifest for the skip-init path.
func LoadExistingWorkspace() (ExistingWorkspace, error) {
	pm, err := manifest.FetchProject()
	if err != nil {
		return ExistingWorkspace{}, err
	}
	ws := ExistingWorkspace{
		ProviderID:          api.NormalizeProvider(pm.Provider),
		Cluster:             strings.TrimSpace(pm.Cluster),
		Region:              strings.TrimSpace(pm.Region),
		Project:             strings.TrimSpace(pm.Project),
		BucketPrefix:        strings.TrimSpace(pm.BucketPrefix),
		AppDomain:           strings.TrimSpace(pm.AppDomain),
		AppDomainConfigured: manifest.AppDomainAlreadyConfigured(pm),
	}
	if pm.Network != nil {
		ws.PluralDNS = strings.TrimSpace(pm.Network.Subdomain)
	}
	if ws.ProviderID == "" {
		return ExistingWorkspace{}, fmt.Errorf("workspace.yaml is missing provider")
	}
	if ws.Cluster == "" {
		return ExistingWorkspace{}, fmt.Errorf("workspace.yaml is missing cluster")
	}
	return ws, nil
}

// PersistAppDomain records the domain prompt answer on an existing workspace.yaml.
func PersistAppDomain(domain string) error {
	pm, err := manifest.FetchProject()
	if err != nil {
		return err
	}
	return pm.PersistAppDomain(domain)
}

// EnsureExistingWorkspace mirrors Plural.ensureWorkspace: Plural DNS check, branch context, gitignore.
// Does not print CLI Highlight lines — the TUI shows its own status.
func EnsureExistingWorkspace(dryRun bool) error {
	proj, err := manifest.FetchProject()
	if err != nil {
		return err
	}

	if !dryRun && proj.Network != nil && proj.Network.PluralDns {
		client := api.NewClient()
		if err := client.CreateDomain(proj.Network.Subdomain); err != nil {
			return err
		}
	}

	branch, err := git.CurrentBranch()
	if err != nil {
		return err
	}
	if proj.Context == nil {
		proj.Context = map[string]interface{}{}
	}
	proj.Context["Branch"] = branch
	if err := proj.Flush(); err != nil {
		return err
	}
	return ensureWorkspaceIgnore()
}

func ensureWorkspaceIgnore() error {
	if !utils.Exists(common.GitIgnoreFile) {
		return common.EnsureGitIgnore()
	}
	// Older and custom workspaces may predate the TUI's log exports.
	return git.AppendGitIgnore(".", []string{common.UpLogPattern})
}

// A custom .gitignore may omit the Plural rules. A failed push can also
// leave local files tracked, in which case adding ignore rules won't help.
func checkWorkspaceFiles(root string) error {
	files, err := git.GitRaw("-C", root, "ls-files", "--cached", "--others", "--exclude-standard", "--",
		"context.yaml", "temp/", common.UpLogPattern, ":(glob)**/.terraform/**", ":(glob)**/terraform.tfstate*")
	if err != nil {
		return err
	}
	if files != "" {
		first, _, _ := strings.Cut(files, "\n")
		return fmt.Errorf("cannot push workspace: Git would include local files such as %s\nCheck .gitignore and remove local files from the index and any unpushed commits before retrying", first)
	}
	return nil
}

// WorkspacePathForTest returns the path Write would use in the current directory.
func WorkspacePathForTest() string {
	if _, err := os.Stat("./workspace.yaml"); err == nil {
		return "./workspace.yaml"
	}
	return manifest.ProjectManifestPath()
}
