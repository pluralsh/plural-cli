package devbox

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/urfave/cli"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/pluralsh/plural-cli/pkg/console"
	"github.com/pluralsh/plural-cli/pkg/devbox/bootstrap"
	"github.com/pluralsh/plural-cli/pkg/devbox/capacity"
	"github.com/pluralsh/plural-cli/pkg/devbox/kubeconfig"
	"github.com/pluralsh/plural-cli/pkg/devbox/naming"
	"github.com/pluralsh/plural-cli/pkg/devbox/preflight"
	"github.com/pluralsh/plural-cli/pkg/devbox/state"
	"github.com/pluralsh/plural-cli/pkg/utils"
)

func (p *Plural) handleUp(c *cli.Context) error {
	if err := refuseRoot(); err != nil {
		return err
	}
	release, err := state.Lock()
	if err != nil {
		return err
	}
	defer release()

	ctx, cancel := signalContext()
	defer cancel()

	if err := p.InitConsoleClient(c.String("token"), c.String("url")); err != nil {
		return err
	}
	consoleURL := p.ConsoleClient.Url()

	st, err := state.Load()
	if err != nil {
		return err
	}
	if st == nil {
		st = &state.State{ConsoleURL: consoleURL}
	}
	if st.ConsoleURL != "" && st.ConsoleURL != consoleURL {
		return fmt.Errorf("this machine is set up with %s; run plural devbox down there before using %s", st.ConsoleURL, consoleURL)
	}
	st.ConsoleURL = consoleURL

	// 1. The cluster.
	if err := ensureCluster(ctx, c, st); err != nil {
		if errors.Is(err, errPrinted) {
			return nil
		}
		return err
	}
	kube, dyn, err := clients(st.Kubeconfig)
	if err != nil {
		return err
	}
	uid, err := kubeconfig.ClusterUID(ctx, kube)
	if err != nil {
		return err
	}
	if st.KubeSystemUID != "" && st.KubeSystemUID != uid {
		return fmt.Errorf("the cluster changed since the last plural devbox up (kube-system %s, expected %s); run plural devbox down first", uid, st.KubeSystemUID)
	}
	st.KubeSystemUID = uid
	if err := st.Save(); err != nil {
		return err
	}

	// 2. Checks.
	report, err := preflight.Run(ctx, kube, preflight.Options{Sandbox: c.String("sandbox"), SkipProbe: c.Bool("skip-checks"), SubstrateInstalled: st.Substrate != nil})
	if err != nil {
		return err
	}
	printReport(report)
	if report.Failed() {
		return errors.New("fix the failed checks above, then re-run plural devbox up")
	}
	st.Arch, st.KVM = report.Node.Arch, report.Node.KVM

	// 3. Console: project, cluster, agent, substrate, runner.
	host, _ := os.Hostname()
	defaultName := naming.Default(host, uid)
	// A re-run keeps the recorded project and cluster: switching would leave the first registration, its agent and
	// its shared substrate behind.
	if err := sameAsRecorded("--project", c.String("project"), projectNameOf(st)); err != nil {
		return err
	}
	if err := sameAsRecorded("--name", c.String("name"), clusterHandleOf(st)); err != nil {
		return err
	}
	projectName := firstOf(c.String("project"), projectNameOf(st), defaultName)
	handle := firstOf(c.String("name"), clusterHandleOf(st), defaultName)

	b := &bootstrap.Bootstrapper{Console: p.ConsoleClient, Kube: kube, Agent: &agent{p: p}, Out: os.Stdout, ChartsURL: c.String("charts-url")}
	marker, err := b.ReadMarker(ctx)
	if err != nil {
		return err
	}
	if err := bootstrap.CheckMarker(marker, consoleURL, projectName); err != nil {
		return err
	}

	project, err := b.EnsureProject(projectName)
	if err != nil {
		return err
	}
	// Reusing the project on a re-run doesn't make it someone else's: keep whether this CLI created it.
	if st.Project != nil && st.Project.ID == project.ID {
		project.Created = project.Created || st.Project.Created
	}
	st.Project = project
	if err := st.Save(); err != nil {
		return err
	}
	cluster, token, reinstallAgent, err := b.EnsureCluster(handle, st.Project)
	if err != nil {
		return err
	}
	st.Cluster = cluster
	if err := st.Save(); err != nil {
		return err
	}
	if err := b.WriteMarker(ctx, bootstrap.Marker{ConsoleURL: consoleURL, Project: projectName, Cluster: handle}); err != nil {
		return fmt.Errorf("marking the cluster as a devbox device: %w", err)
	}

	if err := kubeconfig.Verify(ctx, kube, st.KubeSystemUID); err != nil {
		return err
	}
	if err := b.EnsureAgent(cluster, token, reinstallAgent); err != nil {
		return err
	}

	if st.Substrate, err = b.EnsureSubstrate(st.Project, c.String("substrate-version")); err != nil {
		return err
	}
	if err := st.Save(); err != nil {
		return err
	}

	runnerName := "default"
	if st.Runner(runnerName) == nil && len(st.Runners) == 0 {
		runner, err := planRunner(c, st, report.Node, report.Sandbox, runnerName)
		if err != nil {
			return err
		}
		record, err := b.EnsureRunner(cluster, *runner, c.String("runner-chart-version"))
		if err != nil {
			return err
		}
		st.SetRunner(*record)
		if err := st.Save(); err != nil {
			return err
		}
	}

	utils.Success("Device %s is registered in project %s on %s\n", handle, projectName, consoleURL)
	if wait := c.Duration("wait"); wait > 0 {
		utils.Highlight("Waiting for the runners. Console deploys Agent Substrate first, then the runners; the first devbox image boot takes a few minutes. Changes:\n")
		names := make([]string, 0, len(st.Runners))
		for _, r := range st.Runners {
			names = append(names, r.Name)
		}
		progress := &bootstrap.Progress{Console: p.ConsoleClient, Kube: kube, Dynamic: dyn, Cluster: handle, Runners: names, Out: os.Stdout}
		if err := progress.Wait(ctx, wait); err != nil {
			return err
		}
		utils.Success("Runners ready: %s\n", strings.Join(names, ", "))
	}
	return nil
}

// planRunner sizes a runner from the node's capacity and what the device's other runners already hold.
func planRunner(c *cli.Context, st *state.State, node *preflight.Node, sandbox, name string) (*bootstrap.Runner, error) {
	in := capacity.Input{NodeCPU: node.CPU, NodeMemory: node.Memory, MicroVM: sandbox == preflight.SandboxMicroVM, MaxInstances: int32(c.Int("max-instances"))}
	for _, r := range st.Runners {
		if r.Name == name {
			continue
		}
		cpu, err := resource.ParseQuantity(r.WorkerCPU)
		if err != nil {
			return nil, fmt.Errorf("runner %s's CPU in the state file: %w", r.Name, err)
		}
		memory, err := resource.ParseQuantity(r.WorkerMemory)
		if err != nil {
			return nil, fmt.Errorf("runner %s's memory in the state file: %w", r.Name, err)
		}
		in.UsedCPU.Add(cpu)
		in.UsedMemory.Add(memory)
	}
	for flag, target := range map[string]**resource.Quantity{"cpu": &in.InstanceCPU, "memory": &in.InstanceMemory, "disk": &in.InstanceDisk} {
		if v := c.String(flag); v != "" {
			q, err := resource.ParseQuantity(v)
			if err != nil {
				return nil, fmt.Errorf("--%s %q: %w", flag, v, err)
			}
			*target = &q
		}
	}
	plan, err := capacity.Size(in)
	if err != nil {
		return nil, err
	}

	agents := c.StringSlice("agent")
	if len(agents) == 0 {
		agents = []string{"claude"}
	}
	return &bootstrap.Runner{
		Name:           name,
		Sandbox:        sandbox,
		Agents:         agents,
		Image:          c.String("image"),
		SCMConnections: c.StringSlice("scm-connection"),
		Plan:           *plan,
	}, nil
}

type agent struct {
	p *Plural
}

func (a *agent) Installed() (bool, error) {
	if err := a.p.InitKube(); err != nil {
		return false, err
	}
	return console.IsAlreadyAgentInstalled(a.p.GetClient())
}

// Install installs or upgrades the operator. EnsureAgent only calls it to (re)install, so the "already installed,
// replace it?" prompt is answered yes: a new registration's agent needs its deploy token.
func (a *agent) Install(url, token, clusterID string) error {
	if err := os.Setenv("PLURAL_INSTALL_AGENT_CONFIRM_IF_EXISTS", "true"); err != nil {
		return err
	}
	return a.p.DoInstallOperator(url, token, "", "", clusterID)
}

// sameAsRecorded refuses a flag that names a different project or cluster than the one this machine is set up with.
func sameAsRecorded(flag, value, recorded string) error {
	if value != "" && recorded != "" && value != recorded {
		return fmt.Errorf("this machine is set up with %s %s; run plural devbox down before setting it up as %s", strings.TrimPrefix(flag, "--"), recorded, value)
	}
	return nil
}

func clients(path string) (kubernetes.Interface, dynamic.Interface, error) {
	conf, err := clientcmd.BuildConfigFromFlags("", path)
	if err != nil {
		return nil, nil, err
	}
	kube, err := kubernetes.NewForConfig(conf)
	if err != nil {
		return nil, nil, err
	}
	dyn, err := dynamic.NewForConfig(conf)
	return kube, dyn, err
}

func printReport(r *preflight.Report) {
	for _, res := range r.Results {
		line := fmt.Sprintf("%-22s %s", res.Check, res.Message)
		switch res.Severity {
		case preflight.Fail:
			utils.Error("✗ %s\n", line)
		case preflight.Warn:
			utils.Warn("! %s\n", line)
		default:
			utils.Success("✓ %s\n", line)
		}
		if res.Fix != "" && res.Severity != preflight.Pass {
			fmt.Printf("    %s\n", strings.ReplaceAll(res.Fix, "\n", "\n    "))
		}
	}
}

func firstOf(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func projectNameOf(st *state.State) string {
	if st.Project == nil {
		return ""
	}
	return st.Project.Name
}

func clusterHandleOf(st *state.State) string {
	if st.Cluster == nil {
		return ""
	}
	return st.Cluster.Handle
}
