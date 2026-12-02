package devbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/urfave/cli"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/wait"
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

	st, err := p.loadForUp(c)
	if err != nil {
		return err
	}

	// 1. The cluster.
	if err := ensureCluster(ctx, c, st); err != nil {
		if errors.Is(err, errPrinted) {
			return nil
		}
		return err
	}
	dev, err := pinDevice(ctx, st)
	if err != nil {
		return err
	}

	// 2. Checks.
	report, err := preflight.Run(ctx, dev.kube, preflight.Options{Sandbox: c.String("sandbox"), SkipProbe: c.Bool("skip-checks"), SubstrateInstalled: st.Substrate != nil})
	if err != nil {
		return err
	}
	printReport(report)
	if report.Failed() {
		return errors.New("fix the failed checks above, then re-run plural devbox up")
	}
	st.Arch = report.Node.Arch
	// Without a probe (--skip-checks) the KVM answer is unknown: keep what an earlier run found.
	if report.Node.Probed {
		st.KVM, st.KVMProbed = report.Node.KVM, true
	}

	// 3. Console: project, cluster and agent, then the substrate and runner services.
	projectName, handle, err := deviceNames(c, st, dev.uid)
	if err != nil {
		return err
	}
	st.Charts = charts(c, st)
	b := &bootstrap.Bootstrapper{Console: p.ConsoleClient, Agent: &agent{p: p}, Out: os.Stdout, ChartsURL: st.Charts.URL}
	if err := registerDevice(ctx, b, st, dev, projectName, handle); err != nil {
		return err
	}
	if err := ensureServices(c, b, st, report); err != nil {
		return err
	}

	utils.Success("Device %s is registered in project %s on %s\n", handle, projectName, st.ConsoleURL)
	return waitForRunners(ctx, c, st, dev)
}

// device is the device cluster up works on, with its identity checked against the state file.
type device struct {
	kube kubernetes.Interface
	dyn  dynamic.Interface
	uid  string
}

// loadForUp logs in to Console and loads the state, refusing a setup made with another Console.
func (p *Plural) loadForUp(c *cli.Context) (*state.State, error) {
	if err := p.InitConsoleClient(c.String("token"), c.String("url")); err != nil {
		return nil, err
	}
	consoleURL := p.ConsoleClient.Url()
	st, err := state.Load()
	if err != nil {
		return nil, err
	}
	if st == nil {
		st = &state.State{}
	}
	if st.ConsoleURL != "" && st.ConsoleURL != consoleURL {
		return nil, fmt.Errorf("this machine is set up with %s; run plural devbox down there before using %s", st.ConsoleURL, consoleURL)
	}
	st.ConsoleURL = consoleURL
	return st, nil
}

// pinDevice connects to the device cluster and records its identity; a different cluster than the recorded one is
// refused.
func pinDevice(ctx context.Context, st *state.State) (*device, error) {
	kube, dyn, err := clients(st.Kubeconfig)
	if err != nil {
		return nil, err
	}
	uid, err := kubeconfig.ClusterUID(ctx, kube)
	if err != nil {
		return nil, err
	}
	if st.KubeSystemUID != "" && st.KubeSystemUID != uid {
		return nil, fmt.Errorf("the cluster changed since the last plural devbox up (kube-system %s, expected %s); run plural devbox down first", uid, st.KubeSystemUID)
	}
	st.KubeSystemUID = uid
	return &device{kube: kube, dyn: dyn, uid: uid}, st.Save()
}

// deviceNames picks the project and cluster names. A re-run keeps the recorded ones: switching would leave the
// first registration, its agent and its shared substrate behind.
func deviceNames(c *cli.Context, st *state.State, uid string) (string, string, error) {
	if err := sameAsRecorded("--project", c.String("project"), projectNameOf(st)); err != nil {
		return "", "", err
	}
	if err := sameAsRecorded("--name", c.String("name"), clusterHandleOf(st)); err != nil {
		return "", "", err
	}
	host, _ := os.Hostname()
	defaultName := naming.Default(host, uid)
	return firstOf(c.String("project"), projectNameOf(st), defaultName), firstOf(c.String("name"), clusterHandleOf(st), defaultName), nil
}

// registerDevice ensures the project, the cluster's registration and the agent, saving the state after each step.
func registerDevice(ctx context.Context, b *bootstrap.Bootstrapper, st *state.State, dev *device, projectName, handle string) error {
	// A new registration replaces the cluster's deployment operator, and with it the registration that operator
	// serves: refuse a cluster another Console registration already manages. A setup with a registration on record
	// installed the operator itself.
	if !st.AgentInstalled && st.Cluster == nil {
		installed, err := b.Agent.Installed()
		if err != nil {
			return fmt.Errorf("checking for a deployment operator: %w", err)
		}
		if installed {
			return fmt.Errorf("this cluster already runs a Plural deployment operator (Helm release %s in %s) for another Console "+
				"registration, which registering it again would replace; remove that registration and its operator first, or use another cluster",
				console.ReleaseName, console.OperatorNamespace)
		}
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

	cluster, token, reinstallAgent, err := b.EnsureCluster(handle, dev.uid, st.Project)
	if err != nil {
		return err
	}
	st.Cluster = cluster
	if err := st.Save(); err != nil {
		return err
	}

	if err := kubeconfig.Verify(ctx, dev.kube, st.KubeSystemUID); err != nil {
		return err
	}
	// Recorded first: an install that fails part-way may still leave the operator behind.
	st.AgentInstalled = true
	if err := st.Save(); err != nil {
		return err
	}
	return b.EnsureAgent(cluster, token, reinstallAgent)
}

// ensureServices ensures the project's substrate global service and, on a device without runners, the default one.
func ensureServices(c *cli.Context, b *bootstrap.Bootstrapper, st *state.State, report *preflight.Report) error {
	substrate, err := b.EnsureSubstrate(st.Project, firstOf(st.Charts.SubstrateVersion, bootstrap.DefaultSubstrateVersion))
	if err != nil {
		return err
	}
	// Reusing it on a re-run doesn't make it another device's: keep whether this device created it.
	if st.Substrate != nil && st.Substrate.GlobalServiceID == substrate.GlobalServiceID {
		substrate.Created = substrate.Created || st.Substrate.Created
	}
	st.Substrate = substrate
	if err := st.Save(); err != nil {
		return err
	}

	const runnerName = "default"
	if len(st.Runners) > 0 {
		return nil
	}
	runner, err := planRunner(c, st, report.Node, report.Sandbox, runnerName)
	if err != nil {
		return err
	}
	record, err := b.EnsureRunner(st.Cluster, *runner, st.Charts.RunnerVersion)
	if err != nil {
		return err
	}
	st.SetRunner(*record)
	return st.Save()
}

// waitForRunners waits until the device's runners are ready, unless --wait is 0, printing each runner's status as it
// changes.
func waitForRunners(ctx context.Context, c *cli.Context, st *state.State, dev *device) error {
	timeout := c.Duration("wait")
	if timeout <= 0 {
		return nil
	}
	utils.Highlight("Waiting for the runners. Console deploys Agent Substrate first, then the runners; the first devbox image boot takes a few minutes.\n")
	last := map[string]string{}
	err := wait.PollUntilContextTimeout(ctx, 10*time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		allReady := true
		for _, r := range st.Runners {
			status := runnerStatus(ctx, dev.dyn, r.Name)
			if status != last[r.Name] {
				fmt.Printf("  %s: %s\n", r.Name, status)
				last[r.Name] = status
			}
			allReady = allReady && status == "ready"
		}
		return allReady, nil
	})
	if err != nil {
		return fmt.Errorf("the runners aren't ready after %s; plural devbox status shows where they are, and Console shows the services' errors: %w", timeout, err)
	}
	utils.Success("Runners ready\n")
	return nil
}

// runnerStatus describes a runner's DevboxRunner: ready, not deployed yet, or why it isn't ready.
func runnerStatus(ctx context.Context, dyn dynamic.Interface, name string) string {
	exists, ready, message, err := bootstrap.RunnerStatus(ctx, dyn, name)
	switch {
	case err != nil:
		return "can't read it: " + err.Error()
	case !exists:
		return "not deployed yet (Console syncs Agent Substrate first)"
	case ready:
		return "ready"
	case message == "":
		return "not ready yet"
	default:
		return "not ready: " + message
	}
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

// charts is the chart repository and versions to use: the flags when given, else what up or runner add last used,
// else the defaults. So later runners, and an up without the flags, keep the repository the device uses. The
// agent-substrate version is only kept when it was chosen (--substrate-version): it only matters for a new project's
// service, which should otherwise get the running CLI's default rather than the one an older CLI recorded.
func charts(c *cli.Context, st *state.State) *state.Charts {
	out := state.Charts{URL: c.String("charts-url"), RunnerVersion: c.String("runner-chart-version")}
	if c.IsSet("substrate-version") {
		out.SubstrateVersion = c.String("substrate-version")
	}
	if st.Charts != nil {
		if !c.IsSet("charts-url") && st.Charts.URL != "" {
			out.URL = st.Charts.URL
		}
		if !c.IsSet("runner-chart-version") && st.Charts.RunnerVersion != "" {
			out.RunnerVersion = st.Charts.RunnerVersion
		}
		// runner add has no --substrate-version, so it keeps the recorded one.
		if !c.IsSet("substrate-version") && st.Charts.SubstrateVersion != "" {
			out.SubstrateVersion = st.Charts.SubstrateVersion
		}
	}
	return &out
}
