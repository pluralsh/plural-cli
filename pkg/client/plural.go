package client

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	consoleclient "github.com/pluralsh/console/go/client"
	"github.com/pluralsh/console/go/polly/algorithms"
	"github.com/samber/lo"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	gitutils "github.com/pluralsh/plural-cli/pkg/utils/git"

	"github.com/urfave/cli"

	"github.com/pluralsh/plural-cli/pkg/api"
	"github.com/pluralsh/plural-cli/pkg/common"
	"github.com/pluralsh/plural-cli/pkg/config"
	"github.com/pluralsh/plural-cli/pkg/console"
	"github.com/pluralsh/plural-cli/pkg/kubernetes"
	"github.com/pluralsh/plural-cli/pkg/manifest"
	"github.com/pluralsh/plural-cli/pkg/scm"
	"github.com/pluralsh/plural-cli/pkg/utils"
	"github.com/pluralsh/plural-cli/pkg/wkspace"
)

type Plural struct {
	api.Client
	ConsoleClient console.ConsoleClient
	kubernetes.Kube
}

func (p *Plural) InitKube() error {
	if p.Kube == nil {
		kube, err := kubernetes.Kubernetes()
		if err != nil {
			return err
		}
		p.Kube = kube
	}
	return nil
}

func (p *Plural) InitConsoleClient(token, url string) error {
	if p.ConsoleClient == nil {
		if token == "" {
			conf := console.ReadConfig()
			if conf.Token == "" {
				return fmt.Errorf("you have not set up a console login, you can run `plural cd login` to save your credentials")
			}

			token = conf.Token
			url = conf.Url
		}
		consoleClient, err := console.NewConsoleClient(token, url)
		if err != nil {
			return err
		}
		p.ConsoleClient = consoleClient
	}
	return nil
}

func (p *Plural) InitPluralClient() {
	if p.Client == nil {
		if project, err := manifest.FetchProject(); err == nil && config.Exists() {
			conf := config.Read()
			if owner := project.Owner; owner != nil && conf.Email != owner.Email {
				utils.LogInfo().Printf("Trying to impersonate service account: %s \n", owner.Email)
				if err := p.AssumeServiceAccount(conf, project); err != nil {
					os.Exit(1)
				}
				return
			}
		}

		p.Client = api.NewClient()
	}
}

func (p *Plural) AssumeServiceAccount(conf config.Config, man *manifest.ProjectManifest) error {
	owner := man.Owner
	jwt, email, err := api.FromConfig(&conf).ImpersonateServiceAccount(owner.Email)
	if err != nil {
		utils.Error("You (%s) are not the owner of this repo %s, %v \n", conf.Email, owner.Email, api.GetErrorResponse(err, "ImpersonateServiceAccount"))
		return err
	}
	conf.Email = email
	conf.Token = jwt
	p.Client = api.FromConfig(&conf)
	accessToken, err := p.GrabAccessToken()
	if err != nil {
		utils.Error("failed to create access token, bailing")
		return api.GetErrorResponse(err, "GrabAccessToken")
	}
	conf.Token = accessToken
	config.SetConfig(&conf)
	return nil
}

func (p *Plural) HandleInit(c *cli.Context) error {
	_, err := p.HandleInitWithProject(c)
	return err
}

func (p *Plural) HandleInitWithProject(c *cli.Context) (project *manifest.ProjectManifest, err error) {
	gitCreated := false
	repo := ""
	dryRun := c.Bool("dry-run")
	p.InitPluralClient()

	git, err := wkspace.Preflight(dryRun, c.Bool("ignore-preflights"))
	if err != nil && (git || dryRun) {
		return nil, err
	}

	if utils.Exists("./workspace.yaml") {
		return p.ensureWorkspace(dryRun)
	}

	if err := common.HandleLogin(c); err != nil {
		return nil, err
	}

	prov, err := common.RunPreflights(c)
	if err != nil {
		if !c.Bool("ignore-preflights") {
			fmt.Println("Preflight checks failed. You can rerun with --ignore-preflights to skip these checks.")
			return nil, fmt.Errorf("preflight checks failed: %w", err)
		}
		fmt.Println("Preflight checks failed, but continuing because --ignore-preflights was specified.")
		fmt.Println("Please note that you may encounter issues later on during provisioning.")
		displayWarning(err)
	}

	if !git && common.Affirm("You're attempting to setup plural outside a git repository. Would you like us to set one up for you here?", "PLURAL_INIT_AFFIRM_SETUP_REPO") {
		repo, err = scm.Setup()
		if err != nil {
			return nil, err
		}
		gitCreated = true
	}

	if !git && !gitCreated {
		return nil, fmt.Errorf("you're not in a git repository, either clone one directly or let us set it up for you")
	}

	// Create workspace.yaml when the Git repository is ready.
	if err := prov.Flush(); err != nil {
		return nil, err
	}

	if err = common.EnsureGitIgnore(); err != nil {
		return nil, err
	}

	project, err = manifest.FetchProject()
	if err != nil {
		return nil, err
	}

	utils.Success("Workspace is properly configured!\n")
	if gitCreated {
		utils.Highlight("Be sure to `cd %s` to use your configured git repo\n", repo)
	}

	return project, nil
}

func (p *Plural) ensureWorkspace(dryRun bool) (*manifest.ProjectManifest, error) {
	utils.Highlight("Found workspace.yaml, skipping init as this repo has already been initialized\n")
	proj, err := manifest.FetchProject()
	if err != nil {
		return nil, err
	}

	if !dryRun && proj.Network != nil && proj.Network.PluralDns {
		utils.Highlight("Checking domain...\n")
		if err := p.CreateDomain(proj.Network.Subdomain); err != nil {
			return nil, err
		}
		utils.Highlight("Domain OK\n")
	}

	branch, err := gitutils.CurrentBranch()
	if err != nil {
		return nil, err
	}

	if proj.Context == nil {
		proj.Context = map[string]interface{}{}
	}
	proj.Context["Branch"] = branch
	if err := proj.Flush(); err != nil {
		return nil, err
	}

	if err = common.EnsureGitIgnore(); err != nil {
		return nil, err
	}

	return proj, nil
}

func (p *Plural) DoInstallOperator(url, token, values, chart_loc, clusterId string) error {
	err := p.InitKube()
	if err != nil {
		return err
	}
	alreadyExists, err := console.IsAlreadyAgentInstalled(p.GetClient())
	if err != nil {
		return err
	}
	if alreadyExists && !common.Confirm("Deployment operator is already installed. Do you want to replace it", "PLURAL_INSTALL_AGENT_CONFIRM_IF_EXISTS") {
		utils.Success("Deployment operator is already installed, skipping installation\n")
		return nil
	}

	return p.installOperator(console.AgentInstaller{AllowUpgrade: true}, url, token, values, chart_loc, clusterId)
}

func (p *Plural) installOperator(installer console.AgentInstaller, url, token, values, chart_loc, clusterId string) error {
	err := p.CreateNamespace(console.OperatorNamespace, false)
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return err
	}

	vals := map[string]interface{}{}
	globalVals := map[string]interface{}{}
	version := ""

	if p.ConsoleClient != nil {
		settings, err := p.ConsoleClient.GetGlobalSettings()
		if err != nil {
			utils.Warn("Failed to get the the agent config from global settings, got error: %s", err.Error())
		}
		if err == nil && settings == nil {
			utils.Warn("Failed to get the the agent config from global settings, got no error")
		}
		if err == nil && settings != nil {
			version = strings.Trim(settings.AgentVsn, "v")
			utils.Highlight("Using Agent v%s\n", version)

			if settings.AgentHelmValues != nil {
				cluster, err := p.fetchClusterForAgentHelmValues(settings, clusterId)
				if err != nil {
					return fmt.Errorf("fetching cluster for agent helm values templating: %w", err)
				}

				globalVals, err = console.ResolveAgentHelmValues(settings, cluster)
				if err != nil {
					return err
				}
			} else {
				utils.Highlight("No additional Agent Helm values found\n")
			}
		}
	} else {
		utils.Warn("Console client not initialized, the agent config from global settings will not be used")
	}

	if values != "" {
		if err := utils.YamlFile(values, &vals); err != nil {
			return err
		}
	}
	vals = algorithms.Merge(vals, globalVals)
	err = installer.Install(url, token, console.OperatorNamespace, version, chart_loc, clusterId, vals)
	if err == nil {
		utils.Success("Deployment operator installed successfully\n")
	}
	return err
}

func (p *Plural) ReinstallOperator(c *cli.Context, id, handle *string, chart_loc string) error {
	url, deployToken, clusterId, err := p.operatorCredentials(id, handle)
	if err != nil {
		return err
	}
	return p.DoInstallOperator(url, deployToken, c.String("values"), chart_loc, clusterId)
}

func (p *Plural) operatorCredentials(id, handle *string) (string, string, string, error) {
	deployToken, err := p.ConsoleClient.GetDeployToken(id, handle)
	if err != nil {
		return "", "", "", err
	}
	if strings.TrimSpace(deployToken) == "" {
		return "", "", "", fmt.Errorf("the Console returned an empty deployment token")
	}

	url := p.ConsoleClient.ExtUrl()
	clusterId := lo.FromPtr(id)
	if cluster, err := p.ConsoleClient.GetCluster(id, handle); err == nil && cluster != nil {
		clusterId = cluster.ID
		if agentUrl, err := p.ConsoleClient.AgentUrl(cluster.ID); err == nil {
			url = agentUrl
		}
	}

	return url, deployToken, clusterId, nil
}

func (p *Plural) fetchClusterForAgentHelmValues(
	settings *consoleclient.DeploymentSettingsFragment,
	clusterId string,
) (*consoleclient.ClusterFragment, error) {
	if settings == nil || !lo.FromPtr(settings.AgentHelmValuesTemplateable) {
		return nil, nil
	}
	if clusterId == "" {
		return nil, fmt.Errorf("cluster id is required to render agent helm values")
	}

	return p.ConsoleClient.GetCluster(lo.ToPtr(clusterId), nil)
}

func displayWarning(err error) {
	var outMsg string
	var ee *exec.ExitError
	// check if the error is of type *exec.ExitError to extract stderr
	// it happens for Azure CLI errors for example
	if errors.As(err, &ee) {
		stderr := strings.TrimSpace(string(ee.Stderr))
		if stderr != "" {
			outMsg = fmt.Sprintf("%s: %s", err.Error(), stderr)
		} else {
			outMsg = err.Error()
		}
	} else {
		outMsg = err.Error()
	}
	fmt.Printf("\033[33mWarning:\033[0m %s\n\n", outMsg)
}
