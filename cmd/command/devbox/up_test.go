package devbox

import (
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli"
	"golang.org/x/term"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/pluralsh/plural-cli/pkg/devbox/bootstrap"
	"github.com/pluralsh/plural-cli/pkg/devbox/preflight"
	"github.com/pluralsh/plural-cli/pkg/devbox/state"
)

func TestSameAsRecorded(t *testing.T) {
	// First run, or a flag matching the recorded setup.
	assert.NoError(t, sameAsRecorded("--project", "team", ""))
	assert.NoError(t, sameAsRecorded("--project", "", "team"))
	assert.NoError(t, sameAsRecorded("--project", "team", "team"))

	// A different project or cluster on a re-run would strand the first one.
	assert.ErrorContains(t, sameAsRecorded("--project", "other", "team"), "set up with project team")
	assert.ErrorContains(t, sameAsRecorded("--name", "other", "devbox-orin-abc123"), "set up with name devbox-orin-abc123")
}

func TestAutoSandbox(t *testing.T) {
	// The probe's answer wins.
	assert.Equal(t, "microvm", autoSandbox(&state.State{KVMProbed: true, KVM: true}))
	assert.Equal(t, "gvisor", autoSandbox(&state.State{KVMProbed: true, KVM: false}))

	// Without a probe (up --skip-checks), follow the existing runners when they agree.
	unprobed := &state.State{Runners: []state.Runner{{Name: "a", SandboxClass: "microvm"}, {Name: "b", SandboxClass: "microvm"}}}
	assert.Equal(t, "microvm", autoSandbox(unprobed))
	unprobed.Runners = append(unprobed.Runners, state.Runner{Name: "c", SandboxClass: "gvisor"})
	assert.Equal(t, "gvisor", autoSandbox(unprobed))
	assert.Equal(t, "gvisor", autoSandbox(&state.State{}))
}

func TestPlanRunnerTakesSharedDefaultsUnderFlags(t *testing.T) {
	ctx := func(args ...string) *cli.Context {
		set := flag.NewFlagSet("up", flag.ContinueOnError)
		for _, f := range sizingFlags {
			f.Apply(set)
		}
		require.NoError(t, set.Parse(args))
		return cli.NewContext(nil, set, nil)
	}
	node := &preflight.Node{CPU: resource.MustParse("16"), Memory: resource.MustParse("64Gi"), Probed: true, DiskFree: resource.MustParse("500Gi")}
	shared := &bootstrap.RunnerDefaults{Agents: []string{"codex"}, Image: "ghcr.io/acme/devbox:1", Memory: "8Gi", Disk: "40Gi"}

	r, err := planRunner(ctx(), &state.State{}, node, "gvisor", "default", shared)
	require.NoError(t, err)
	assert.Equal(t, []string{"codex"}, r.Agents)
	assert.Equal(t, "ghcr.io/acme/devbox:1", r.Image)
	assert.Equal(t, "8Gi", r.Plan.InstanceMemory.String())
	assert.Equal(t, "40Gi", r.Plan.InstanceDisk.String())

	r, err = planRunner(ctx("--agent", "pi", "--memory", "2Gi"), &state.State{}, node, "gvisor", "default", shared)
	require.NoError(t, err)
	assert.Equal(t, []string{"pi"}, r.Agents, "flags win")
	assert.Equal(t, "2Gi", r.Plan.InstanceMemory.String())
	assert.Equal(t, "40Gi", r.Plan.InstanceDisk.String(), "what no flag sets still comes from the project")

	r, err = planRunner(ctx(), &state.State{}, node, "gvisor", "default", nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"claude"}, r.Agents)
	assert.Equal(t, "20Gi", r.Plan.InstanceDisk.String())

	_, err = planRunner(ctx("--agent", "claud"), &state.State{}, node, "gvisor", "default", nil)
	assert.ErrorContains(t, err, `unknown agent "claud"`)
}

func TestDiskBudget(t *testing.T) {
	probed := &preflight.Node{Probed: true, DiskFree: resource.MustParse("500Gi")}
	st := &state.State{Runners: []state.Runner{{Name: "first", DiskBudget: "200Gi"}}}

	// A new runner gets the free space less the other runners' budgets.
	b, err := diskBudget("", st, probed, "second")
	require.NoError(t, err)
	assert.Equal(t, "300Gi", b.String())

	// A runner keeps the budget it was set up with, and the flag overrides everything.
	b, err = diskBudget("", st, probed, "first")
	require.NoError(t, err)
	assert.Equal(t, "200Gi", b.String())
	b, err = diskBudget("80Gi", st, nil, "first")
	require.NoError(t, err)
	assert.Equal(t, "80Gi", b.String())

	_, err = diskBudget("", st, &preflight.Node{}, "second")
	assert.ErrorContains(t, err, "set --disk-budget", "without a probe the flag is required")
	b, err = diskBudget("", st, &preflight.Node{}, "first")
	require.NoError(t, err)
	assert.Equal(t, "200Gi", b.String(), "a Linux re-run can keep its budget without a probe")
	_, err = diskBudget("", st, &preflight.Node{Probed: true, DiskFree: resource.MustParse("150Gi")}, "second")
	assert.ErrorContains(t, err, "no disk left")
	_, err = diskBudget("0", st, probed, "second")
	assert.ErrorContains(t, err, "more than zero")
	_, err = diskBudget("lots", st, probed, "second")
	assert.ErrorContains(t, err, "--disk-budget")

	b, err = diskBudget("100Gi", st, probed, "second")
	require.NoError(t, err)
	assert.Equal(t, "100Gi", b.String())
	b, err = diskBudget("", st, probed, "first")
	require.NoError(t, err)
	assert.Equal(t, "200Gi", b.String(), "a runner with a budget keeps it")
}

func TestWSLRunnerBudgetProposal(t *testing.T) {
	node := &preflight.Node{
		CPU: resource.MustParse("16"), Memory: resource.MustParse("64Gi"),
		WSL: true, Probed: true, DiskFree: resource.MustParse("941Gi"),
	}
	report := &preflight.Report{Node: node, Sandbox: preflight.SandboxGVisor}
	st := &state.State{}

	c := sizingContext(t)
	assert.True(t, needsWSLDiskBudget(c, node, nil))
	r, err := planDefaultRunner(c, nil, st, report)
	require.NoError(t, err)
	assert.Equal(t, "20Gi", r.Plan.InstanceDisk.String())
	assert.Equal(t, "35Gi", r.Plan.DiskSize.String())
	assert.EqualValues(t, 1, r.Plan.MaxInstances)
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		assert.ErrorContains(t, confirmWSLDiskBudget(c, st, node, r), "--disk-budget for non-interactive use")
	}

	recordDefaultRunner(st, r, true)
	path := filepath.Join(t.TempDir(), "devbox.yml")
	require.NoError(t, st.SaveTo(path))
	st, err = state.LoadFrom(path)
	require.NoError(t, err)
	own := st.Runner(bootstrap.DefaultRunnerName)
	assert.False(t, needsWSLDiskBudget(c, node, own))
	assert.NoError(t, confirmWSLDiskBudget(c, st, node, r))
	r, err = planDefaultRunner(c, nil, st, report)
	require.NoError(t, err)
	assert.Equal(t, "35Gi", r.Plan.DiskSize.String())

	// Legacy budgets are untrusted with or without a probe.
	own.DiskBudget, own.DiskBudgetConfirmedOnWSL = "941Gi", false
	node.Probed = false
	assert.True(t, needsWSLDiskBudget(c, node, own))
	r, err = planDefaultRunner(c, nil, st, report)
	require.NoError(t, err)
	assert.Equal(t, "35Gi", r.Plan.DiskSize.String())

	own.MaxInstances = 3
	r, err = planDefaultRunner(c, nil, st, report)
	require.NoError(t, err)
	assert.Equal(t, "35Gi", r.Plan.DiskSize.String(), "start with one instance if the legacy budget and count were inferred")
	node.Probed = true
	_, err = diskBudget("", st, node, bootstrap.DefaultRunnerName)
	assert.ErrorContains(t, err, "WSL disk budget must be explicit or confirmed")

	c = sizingContext(t, "--disk", "30Gi", "--max-instances", "2")
	added, err := planRunner(c, st, node, report.Sandbox, "small", nil)
	require.NoError(t, err)
	assert.Equal(t, "95Gi", added.Plan.DiskSize.String())
	assert.EqualValues(t, 2, added.Plan.MaxInstances)

	added, err = planRunner(sizingContext(t), st, node, preflight.SandboxMicroVM, "small", nil)
	require.NoError(t, err)
	assert.Equal(t, "85Gi", added.Plan.DiskSize.String())

	c = sizingContext(t, "--disk-budget", "60Gi")
	r, err = planDefaultRunner(c, nil, st, report)
	require.NoError(t, err)
	assert.Equal(t, "60Gi", r.Plan.DiskSize.String())
	assert.NoError(t, confirmWSLDiskBudget(c, st, node, r))

	recordDefaultRunner(st, r, true)
	c = sizingContext(t, "--max-instances", "2")
	assert.True(t, needsWSLDiskBudget(c, node, st.Runner(bootstrap.DefaultRunnerName)))
	r, err = planDefaultRunner(c, nil, st, report)
	require.NoError(t, err)
	assert.Equal(t, "70Gi", r.Plan.DiskSize.String())
}

func TestCharts(t *testing.T) {
	ctx := func(args ...string) *cli.Context {
		set := flag.NewFlagSet("up", flag.ContinueOnError)
		set.String("charts-url", bootstrap.ChartsRepository, "")
		set.String("runner-chart-version", bootstrap.DefaultRunnerVersion, "")
		require.NoError(t, set.Parse(args))
		return cli.NewContext(nil, set, nil)
	}
	recorded := &state.State{Charts: &state.Charts{URL: "https://mirror.example/charts", RunnerVersion: "0.1.0-byod.1"}}

	// A first run uses the defaults.
	assert.Equal(t, &state.Charts{URL: bootstrap.ChartsRepository, RunnerVersion: bootstrap.DefaultRunnerVersion},
		charts(ctx(), &state.State{}))
	// A run without the flags keeps what the device was set up from.
	assert.Equal(t, recorded.Charts, charts(ctx(), recorded))
	// Flags win.
	assert.Equal(t, &state.Charts{URL: "oci://other", RunnerVersion: "0.1.0-byod.1"},
		charts(ctx("--charts-url", "oci://other"), recorded))
}

func sizingContext(t *testing.T, args ...string) *cli.Context {
	t.Helper()
	set := flag.NewFlagSet("up", flag.ContinueOnError)
	for _, f := range sizingFlags {
		f.Apply(set)
	}
	require.NoError(t, set.Parse(args))
	return cli.NewContext(nil, set, nil)
}

func TestPlanDefaultRunner(t *testing.T) {
	node := &preflight.Node{CPU: resource.MustParse("16"), Memory: resource.MustParse("64Gi"), Probed: true, DiskFree: resource.MustParse("500Gi")}
	report := &preflight.Report{Node: node, Sandbox: "microvm"}

	t.Run("first run takes the probe's sandbox and ignores the catalog's settings", func(t *testing.T) {
		r, err := planDefaultRunner(sizingContext(t, "--agent", "claud", "--image", "x"), nil, &state.State{}, report)
		require.NoError(t, err)
		assert.Equal(t, "microvm", r.Sandbox)
		assert.Empty(t, r.Agents, "agents come from the catalog, unvalidated flags are ignored")
		assert.Empty(t, r.Image)
	})

	recorded := &state.State{Runners: []state.Runner{{
		Name: bootstrap.DefaultRunnerName, Catalog: true, SandboxClass: "gvisor", WorkerCPU: "4", WorkerMemory: "8Gi",
		InstanceCPU: "1", InstanceMemory: "3Gi", InstanceDisk: "30Gi", MaxInstances: 2, DiskBudget: "100Gi",
	}}}

	t.Run("a re-run keeps the recorded sandbox and sizes", func(t *testing.T) {
		r, err := planDefaultRunner(sizingContext(t), nil, recorded, report)
		require.NoError(t, err)
		assert.Equal(t, "gvisor", r.Sandbox)
		assert.Equal(t, "1", r.Plan.InstanceCPU.String())
		assert.Equal(t, "3Gi", r.Plan.InstanceMemory.String())
		assert.Equal(t, "30Gi", r.Plan.InstanceDisk.String())
		assert.Equal(t, int32(2), r.Plan.MaxInstances)

		r, err = planDefaultRunner(sizingContext(t, "--sandbox", "gvisor", "--memory", "2Gi", "--max-instances", "1"), nil, recorded, report)
		require.NoError(t, err)
		assert.Equal(t, "2Gi", r.Plan.InstanceMemory.String(), "flags win")
		assert.Equal(t, int32(1), r.Plan.MaxInstances)
	})

	t.Run("refuses another sandbox", func(t *testing.T) {
		_, err := planDefaultRunner(sizingContext(t, "--sandbox", "microvm"), nil, recorded, report)
		assert.ErrorContains(t, err, "can't change to microvm")
	})
}

func TestRecordDefaultRunner(t *testing.T) {
	node := &preflight.Node{CPU: resource.MustParse("16"), Memory: resource.MustParse("64Gi"), Probed: true, DiskFree: resource.MustParse("500Gi")}
	r, err := sizeRunner(sizingContext(t), &state.State{}, node, "gvisor", bootstrap.DefaultRunnerName, nil)
	require.NoError(t, err)

	// A re-run replaces the recorded plan.
	st := &state.State{Runners: []state.Runner{{Name: bootstrap.DefaultRunnerName, Catalog: true, SandboxClass: "gvisor", MaxInstances: 9}}}
	recordDefaultRunner(st, r, false)
	require.Len(t, st.Runners, 1)
	got := st.Runners[0]
	assert.True(t, got.Catalog)
	assert.Empty(t, got.ServiceID)
	assert.Equal(t, "gvisor", got.SandboxClass)
	assert.Equal(t, r.Plan.InstanceMemory.String(), got.InstanceMemory)
	assert.Equal(t, r.Plan.MaxInstances, got.MaxInstances)
	assert.NotEmpty(t, got.DiskBudget)
}

func TestPickProjectNeedsFlagWithoutTerminal(t *testing.T) {
	if term.IsTerminal(int(os.Stdin.Fd())) {
		t.Skip("stdin is a terminal")
	}
	_, err := pickProject(nil)
	assert.ErrorContains(t, err, "--project")
}

func TestDevboxes(t *testing.T) {
	assert.Equal(t, "1 devbox", bootstrap.Devboxes(1))
	assert.Equal(t, "up to 5 devboxes", bootstrap.Devboxes(5))
}
