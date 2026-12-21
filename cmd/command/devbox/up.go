package devbox

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"time"

	"github.com/AlecAivazis/survey/v2"
	"github.com/urfave/cli"
	"golang.org/x/term"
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

	// 0. The project the service catalog set up, before anything changes on the host.
	if err := sameAsRecorded("--project", c.String("project"), projectNameOf(st)); err != nil {
		return err
	}
	b := &bootstrap.Bootstrapper{Console: p.ConsoleClient, Agent: &agent{p: p}, Out: os.Stdout}
	projectName := firstOf(c.String("project"), projectNameOf(st))
	if projectName == "" {
		if projectName, err = pickProject(b); err != nil {
			return err
		}
	}
	if err := useProject(b, st, projectName); err != nil {
		return err
	}
	for _, flag := range []string{"runner-chart-version", "charts-url"} {
		if c.IsSet(flag) {
			utils.Warn("--%s only applies to plural devbox runner add: the project's service catalog setup picks the default runner's chart\n", flag)
		}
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

	// 3. Console: the cluster with its default runner's sizes, and the agent. Console deploys Agent Substrate and the
	// runner from the project's global services.
	handle, err := deviceName(c, st, dev.uid)
	if err != nil {
		return err
	}
	st.Charts = charts(c, st)
	runner, err := planDefaultRunner(c, b, st, report)
	if err != nil {
		return err
	}
	if err := confirmWSLDiskBudget(c, st, report.Node, runner); err != nil {
		return err
	}
	if err := registerDevice(ctx, b, st, dev, handle, runner, report.Node.WSL); err != nil {
		return err
	}

	utils.Success("Device %s is registered in project %s on %s\n", handle, projectName, st.ConsoleURL)
	if err := waitForRunners(ctx, c, st, dev); err != nil {
		return err
	}
	st.SetupPending = false
	return st.Save()
}

// pickProject asks which of the projects the service catalog set up for devices this one joins.
func pickProject(b *bootstrap.Bootstrapper) (string, error) {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return "", fmt.Errorf("pass the device's project with --project: a project the service catalog set up for devices. To make one, %s", bootstrap.CatalogHint)
	}
	projects, err := b.DeviceProjects()
	if err != nil {
		return "", err
	}
	if len(projects) == 0 {
		return "", fmt.Errorf("no project you can read is set up for devices yet: %s", bootstrap.CatalogHint)
	}
	var name string
	prompt := &survey.Select{Message: "Project for this device:", Options: projects}
	if err := survey.AskOne(prompt, &name, survey.WithValidator(survey.Required)); err != nil {
		return "", err
	}
	return name, nil
}

// useProject records the device's project, after checking the service catalog set it up. The project and its
// Agent Substrate are the catalog's, so down never deletes them.
func useProject(b *bootstrap.Bootstrapper, st *state.State, name string) error {
	project, substrate, err := b.DeviceProject(name)
	if err != nil {
		return err
	}
	fmt.Printf("Using project %s and its Agent Substrate (%s)\n", project.Name, substrate.Name)
	st.Project, st.Substrate = project, substrate
	return st.Save()
}

// planDefaultRunner sizes the default runner from the node, the sizing flags and the project's shared settings. Its
// agents, image and SCM connections come from the project's catalog setup instead. A re-run keeps its sandbox
// class, which can't change once the runner exists.
func planDefaultRunner(c *cli.Context, b *bootstrap.Bootstrapper, st *state.State, report *preflight.Report) (*bootstrap.Runner, error) {
	for _, flag := range []string{"agent", "image", "scm-connection"} {
		if c.IsSet(flag) {
			utils.Warn("Ignoring --%s: the default runner's agents, image and SCM connections come from the project's service catalog setup; runner add uses it\n", flag)
		}
	}
	sandbox := report.Sandbox
	if own := st.Runner(bootstrap.DefaultRunnerName); own != nil && own.SandboxClass != "" {
		if c.IsSet("sandbox") && c.String("sandbox") != preflight.SandboxAuto && c.String("sandbox") != own.SandboxClass {
			return nil, fmt.Errorf("the default runner runs %s devboxes, which can't change to %s", own.SandboxClass, c.String("sandbox"))
		}
		sandbox = own.SandboxClass
	}
	return sizeRunner(c, st, report.Node, sandbox, bootstrap.DefaultRunnerName, sharedDefaults(b, st.Project))
}

// recordDefaultRunner records the catalog's default runner with its plan.
func recordDefaultRunner(st *state.State, r *bootstrap.Runner, wsl bool) {
	st.SetRunner(state.Runner{
		Name:                     r.Name,
		Catalog:                  true,
		SandboxClass:             r.Sandbox,
		InstanceCPU:              r.Plan.InstanceCPU.String(),
		InstanceMemory:           r.Plan.InstanceMemory.String(),
		InstanceDisk:             r.Plan.InstanceDisk.String(),
		WorkerCPU:                r.Plan.WorkerCPU.String(),
		WorkerMemory:             r.Plan.WorkerMemory.String(),
		MaxInstances:             r.Plan.MaxInstances,
		DiskBudget:               bootstrap.DeviceRunnerOf(*r).DiskSize,
		DiskBudgetConfirmedOnWSL: wsl,
	})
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

// deviceName picks the cluster's handle. A re-run keeps the recorded one: switching would leave the first
// registration and its agent behind.
func deviceName(c *cli.Context, st *state.State, uid string) (string, error) {
	if err := sameAsRecorded("--name", c.String("name"), clusterHandleOf(st)); err != nil {
		return "", err
	}
	host, _ := os.Hostname()
	return firstOf(c.String("name"), clusterHandleOf(st), naming.Default(host, uid)), nil
}

// registerDevice ensures the cluster's registration, carrying the default runner's sizes, and the agent, saving the
// state after each step. The default runner is recorded as soon as the registration is, since Console may deploy it
// from then on, so a down after an interrupted up still removes it.
func registerDevice(ctx context.Context, b *bootstrap.Bootstrapper, st *state.State, dev *device, handle string, runner *bootstrap.Runner, wsl bool) error {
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

	cluster, token, reinstallAgent, err := b.EnsureCluster(handle, dev.uid, st.Project, bootstrap.DeviceRunnerOf(*runner))
	if err != nil {
		return err
	}
	st.Cluster = cluster
	st.SetupPending = true
	recordDefaultRunner(st, runner, wsl)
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

// sharedDefaults reads the project's shared runner settings. Without them, or without the access to read them,
// the runner gets its flags and the built-in defaults.
func sharedDefaults(b *bootstrap.Bootstrapper, project *state.Project) *bootstrap.RunnerDefaults {
	if project == nil {
		return nil
	}
	d, err := b.RunnerDefaults(project)
	if err != nil {
		utils.Warn("Not using the project's shared runner settings: %v. Reading them needs read access to project %s.\n", err, project.Name)
		return nil
	}
	if d != nil {
		fmt.Printf("Using project %s's shared runner settings where no flag is given (see plural devbox defaults get)\n", project.Name)
	}
	return d
}

func firstNonEmpty(values ...[]string) []string {
	for _, v := range values {
		if len(v) > 0 {
			return v
		}
	}
	return nil
}

// planRunner plans a runner: its sizes (sizeRunner), and its agents, image and SCM connections, where flags win over
// the project's shared settings (defaults, which may be nil), which win over the built-in defaults.
func planRunner(c *cli.Context, st *state.State, node *preflight.Node, sandbox, name string, defaults *bootstrap.RunnerDefaults) (*bootstrap.Runner, error) {
	var shared bootstrap.RunnerDefaults
	if defaults != nil {
		shared = *defaults
	}
	runner, err := sizeRunner(c, st, node, sandbox, name, defaults)
	if err != nil {
		return nil, err
	}
	agents := firstNonEmpty(c.StringSlice("agent"), shared.Agents, []string{"claude"})
	if err := bootstrap.ValidateAgents(agents); err != nil {
		return nil, err
	}
	runner.Agents = agents
	runner.Image = firstOf(c.String("image"), shared.Image)
	runner.SCMConnections = firstNonEmpty(c.StringSlice("scm-connection"), shared.SCMConnections)
	return runner, nil
}

// sizeRunner sizes a runner from the node's capacity and what the device's other runners already hold. For each
// size, a flag wins over what the runner was last planned with (a re-run of up keeps it), which wins over the
// project's shared settings (defaults, which may be nil), which win over the built-in defaults.
func sizeRunner(c *cli.Context, st *state.State, node *preflight.Node, sandbox, name string, defaults *bootstrap.RunnerDefaults) (*bootstrap.Runner, error) {
	var shared bootstrap.RunnerDefaults
	if defaults != nil {
		shared = *defaults
	}
	var own state.Runner
	if r := st.Runner(name); r != nil {
		own = *r
	}
	requested := c.Int("max-instances")
	if requested < 0 || requested > math.MaxInt32 {
		return nil, fmt.Errorf("--max-instances must be between 0 and %d, got %d", math.MaxInt32, requested)
	}
	in := capacity.Input{NodeCPU: node.CPU, NodeMemory: node.Memory, MicroVM: sandbox == preflight.SandboxMicroVM, MaxInstances: int32(requested)}
	proposeBudget := needsWSLDiskBudget(c, node, &own)
	// A count inferred alongside an old, unconfirmed WSL budget may be inflated too.
	if !c.IsSet("max-instances") && own.MaxInstances > 0 && (!proposeBudget || own.DiskBudgetConfirmedOnWSL) {
		in.MaxInstances = own.MaxInstances
	}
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
	for _, size := range []struct {
		flag, recorded, shared string
		target                 **resource.Quantity
	}{
		{"cpu", own.InstanceCPU, shared.CPU, &in.InstanceCPU},
		{"memory", own.InstanceMemory, shared.Memory, &in.InstanceMemory},
		{"disk", own.InstanceDisk, shared.Disk, &in.InstanceDisk},
	} {
		v, from := c.String(size.flag), "--"+size.flag
		if v == "" {
			v, from = size.recorded, "runner "+name+"'s "+size.flag+" in the state file"
		}
		if v == "" {
			v, from = size.shared, "the project's shared "+size.flag
		}
		if v != "" {
			q, err := resource.ParseQuantity(v)
			if err != nil {
				return nil, fmt.Errorf("%s %q: %w", from, v, err)
			}
			*size.target = &q
		}
	}
	if proposeBudget {
		in.ProposeDiskBudget = true
	} else {
		budget, err := diskBudget(c.String("disk-budget"), st, node, name)
		if err != nil {
			return nil, err
		}
		in.DiskBudget = budget
	}
	plan, err := capacity.Size(in)
	if err != nil {
		return nil, err
	}
	return &bootstrap.Runner{Name: name, Sandbox: sandbox, Plan: *plan}, nil
}

// needsWSLDiskBudget recognizes legacy state and sizing changes that need a new proposal.
func needsWSLDiskBudget(c *cli.Context, node *preflight.Node, own *state.Runner) bool {
	return node != nil && node.WSL && c.String("disk-budget") == "" &&
		(own == nil || !own.DiskBudgetConfirmedOnWSL || own.DiskBudget == "" ||
			c.IsSet("disk") || c.IsSet("memory") || c.IsSet("max-instances"))
}

func confirmWSLDiskBudget(c *cli.Context, st *state.State, node *preflight.Node, r *bootstrap.Runner) error {
	if !needsWSLDiskBudget(c, node, st.Runner(r.Name)) {
		return nil
	}
	budget := r.Plan.DiskSize.String()
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return fmt.Errorf("on WSL, pass --disk-budget for non-interactive use. The proposed budget for %s is %s. Check that it fits on the Windows drive alongside other runners", r.Name, budget)
	}
	message := fmt.Sprintf("On WSL, runner %s can use up to %s for %s (%s per devbox for its home, plus snapshots and other overhead). The disk probe only sees the virtual disk. Does this budget fit on the Windows drive alongside other runners?",
		r.Name, budget, bootstrap.Devboxes(r.Plan.MaxInstances), r.Plan.InstanceDisk.String())
	var confirmed bool
	if err := survey.AskOne(&survey.Confirm{Message: message}, &confirmed); err != nil {
		return err
	}
	if !confirmed {
		return errors.New("WSL disk budget declined. Rerun with a suitable --disk-budget or adjust the instance sizes")
	}
	return nil
}

// diskBudget uses the flag, the runner's recorded budget, or the probe's free space less other runners' budgets.
// WSL callers with no approved budget use a proposal instead.
func diskBudget(flag string, st *state.State, node *preflight.Node, name string) (*resource.Quantity, error) {
	if flag != "" {
		q, err := resource.ParseQuantity(flag)
		if err != nil {
			return nil, fmt.Errorf("--disk-budget %q: %w", flag, err)
		}
		if q.Sign() <= 0 {
			return nil, fmt.Errorf("--disk-budget must be more than zero, got %s", q.String())
		}
		return &q, nil
	}
	wsl := node != nil && node.WSL
	if own := st.Runner(name); own != nil && own.DiskBudget != "" && (!wsl || own.DiskBudgetConfirmedOnWSL) {
		q, err := resource.ParseQuantity(own.DiskBudget)
		if err != nil {
			return nil, fmt.Errorf("runner %s's disk budget in the state file: %w", name, err)
		}
		return &q, nil
	}
	if wsl {
		return nil, errors.New("the WSL disk budget must be explicit or confirmed")
	}
	if node == nil || !node.Probed {
		return nil, errors.New("set --disk-budget: without the host probe the CLI can't see how much disk the node has for devboxes")
	}
	budget := node.DiskFree.DeepCopy()
	var others resource.Quantity
	for _, r := range st.Runners {
		if r.Name == name {
			continue
		}
		q, err := resource.ParseQuantity(r.DiskBudget)
		if err != nil {
			return nil, fmt.Errorf("runner %s's disk budget in the state file: %w", r.Name, err)
		}
		others.Add(q)
	}
	budget.Sub(others)
	if budget.Sign() <= 0 {
		return nil, fmt.Errorf("no disk left for runner %s: %s is free under /var/lib/ate and the device's other runners have %s budgeted; free up space or set --disk-budget",
			name, node.DiskFree.String(), others.String())
	}
	return &budget, nil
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

// charts is the chart repository and runner chart version runner add uses: the flags when given, else what was last
// used, else the defaults. So later runners keep the repository the device uses. The catalog's global services pick
// Agent Substrate's and the default runner's charts.
func charts(c *cli.Context, st *state.State) *state.Charts {
	out := state.Charts{URL: c.String("charts-url"), RunnerVersion: c.String("runner-chart-version")}
	if st.Charts != nil {
		if !c.IsSet("charts-url") && st.Charts.URL != "" {
			out.URL = st.Charts.URL
		}
		if !c.IsSet("runner-chart-version") && st.Charts.RunnerVersion != "" {
			out.RunnerVersion = st.Charts.RunnerVersion
		}
	}
	return &out
}
