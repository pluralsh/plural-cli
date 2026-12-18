package devbox

import (
	"errors"
	"fmt"
	"os"
	"regexp"

	"github.com/urfave/cli"

	"github.com/pluralsh/plural-cli/pkg/devbox/bootstrap"
	"github.com/pluralsh/plural-cli/pkg/devbox/kubeconfig"
	"github.com/pluralsh/plural-cli/pkg/devbox/preflight"
	"github.com/pluralsh/plural-cli/pkg/devbox/state"
	"github.com/pluralsh/plural-cli/pkg/utils"
)

var runnerName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,40}[a-z0-9])?$`)

// loadSetup reads the state of a finished plural devbox up, which runner commands need.
func loadSetup() (*state.State, error) {
	st, err := state.Load()
	if err != nil {
		return nil, err
	}
	if st == nil || st.Cluster == nil || st.Project == nil {
		return nil, errors.New("this machine isn't a devbox device yet; run plural devbox up first")
	}
	return st, nil
}

func (p *Plural) handleRunnerAdd(c *cli.Context) error {
	if err := refuseRoot(); err != nil {
		return err
	}
	name := c.Args().First()
	if !runnerName.MatchString(name) {
		return fmt.Errorf("runner name %q must be lowercase letters, digits and '-'", name)
	}
	release, err := state.Lock()
	if err != nil {
		return err
	}
	defer release()

	st, err := loadSetup()
	if err != nil {
		return err
	}
	if name == bootstrap.DefaultRunnerName {
		return fmt.Errorf("runner %s is the one the project's service catalog setup deploys; pick another name", name)
	}
	if st.Runner(name) != nil {
		return fmt.Errorf("runner %s already exists", name)
	}
	if err := p.InitConsoleClient(c.String("token"), c.String("url")); err != nil {
		return err
	}
	if p.ConsoleClient.Url() != st.ConsoleURL {
		return fmt.Errorf("this machine is set up with %s, not %s", st.ConsoleURL, p.ConsoleClient.Url())
	}

	ctx, cancel := signalContext()
	defer cancel()
	kube, dyn, err := clients(st.Kubeconfig)
	if err != nil {
		return err
	}
	if err := kubeconfig.Verify(ctx, kube, st.KubeSystemUID); err != nil {
		return err
	}

	// Reuse the sandbox checks from up. Probe here only for automatic disk sizing on non-WSL nodes.
	probe := st.KVMProbed && c.String("disk-budget") == ""
	report, err := preflight.Run(ctx, kube, preflight.Options{
		SkipProbe: !probe, SkipWSLProbe: true, Sandbox: preflight.SandboxGVisor,
	})
	if err != nil {
		return err
	}
	if report.Node == nil {
		printReport(report)
		return errors.New("the device's node isn't ready")
	}
	if probe && !report.Node.WSL && !report.Node.Probed {
		// Say why before sizing asks for --disk-budget.
		printReport(report)
	}
	sandbox := c.String("sandbox")
	if sandbox == preflight.SandboxAuto || sandbox == "" {
		sandbox = autoSandbox(st)
	}
	// Only refuse what the probe ruled out: after up --skip-checks, KVM is unknown, not absent.
	if sandbox == preflight.SandboxMicroVM && st.KVMProbed && !st.KVM {
		return errors.New("microvm needs /dev/kvm, which plural devbox up didn't find on this node")
	}

	st.Charts = charts(c, st)
	b := &bootstrap.Bootstrapper{Console: p.ConsoleClient, Out: os.Stdout, ChartsURL: st.Charts.URL}

	// Sizing fails, saying what's left, when another runner doesn't fit next to the existing ones.
	runner, err := planRunner(c, st, report.Node, sandbox, name, sharedDefaults(b, st.Project))
	if err != nil {
		return err
	}
	if err := confirmWSLDiskBudget(c, st, report.Node, runner); err != nil {
		return err
	}
	record, err := b.EnsureRunner(ctx, dyn, st.Cluster, *runner, st.Charts.RunnerVersion, report.Node.WSL)
	if err != nil {
		return err
	}
	st.SetRunner(*record)
	return st.Save()
}

// autoSandbox is the sandbox an "auto" runner gets: microvm when the probe found /dev/kvm, gvisor when it didn't,
// and without a probe (up --skip-checks) the class the existing runners share, else gvisor.
func autoSandbox(st *state.State) string {
	if st.KVMProbed {
		if st.KVM {
			return preflight.SandboxMicroVM
		}
		return preflight.SandboxGVisor
	}
	shared := ""
	for _, r := range st.Runners {
		if shared != "" && r.SandboxClass != shared {
			return preflight.SandboxGVisor
		}
		shared = r.SandboxClass
	}
	if shared == "" {
		return preflight.SandboxGVisor
	}
	return shared
}

func (p *Plural) handleRunnerRemove(c *cli.Context) error {
	if err := refuseRoot(); err != nil {
		return err
	}
	name := c.Args().First()
	release, err := state.Lock()
	if err != nil {
		return err
	}
	defer release()

	st, err := loadSetup()
	if err != nil {
		return err
	}
	r := st.Runner(name)
	if r == nil {
		return fmt.Errorf("no runner %s", name)
	}
	if r.Catalog {
		return fmt.Errorf("runner %s comes from the project's service catalog setup and goes with plural devbox down", name)
	}
	if err := p.InitConsoleClient(c.String("token"), c.String("url")); err != nil {
		return err
	}
	if p.ConsoleClient.Url() != st.ConsoleURL {
		return fmt.Errorf("this machine is set up with %s, not %s", st.ConsoleURL, p.ConsoleClient.Url())
	}
	b := &bootstrap.Bootstrapper{Console: p.ConsoleClient, Out: os.Stdout}
	if err := b.RemoveRunner(*r); err != nil {
		return err
	}
	st.RemoveRunner(name)
	if err := st.Save(); err != nil {
		return err
	}
	utils.Success("Removed runner %s; its devboxes are deleted\n", name)
	return nil
}
