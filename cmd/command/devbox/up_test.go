package devbox

import (
	"flag"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli"

	"github.com/pluralsh/plural-cli/pkg/devbox/bootstrap"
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

func TestCharts(t *testing.T) {
	ctx := func(args ...string) *cli.Context {
		set := flag.NewFlagSet("up", flag.ContinueOnError)
		set.String("charts-url", bootstrap.ChartsRepository, "")
		set.String("runner-chart-version", bootstrap.DefaultRunnerVersion, "")
		set.String("substrate-version", bootstrap.DefaultSubstrateVersion, "")
		require.NoError(t, set.Parse(args))
		return cli.NewContext(nil, set, nil)
	}
	recorded := &state.State{Charts: &state.Charts{URL: "https://mirror.example/charts", RunnerVersion: "0.1.0-byod.1", SubstrateVersion: "0.1.2-byod.1"}}

	// A first up uses the defaults, and records no agent-substrate version: a later CLI's default applies.
	assert.Equal(t, &state.Charts{URL: bootstrap.ChartsRepository, RunnerVersion: bootstrap.DefaultRunnerVersion},
		charts(ctx(), &state.State{}))
	// A chosen agent-substrate version is recorded.
	assert.Equal(t, "0.1.2-byod.1", charts(ctx("--substrate-version", "0.1.2-byod.1"), &state.State{}).SubstrateVersion)
	// An up without the flags keeps what the device was set up from.
	assert.Equal(t, recorded.Charts, charts(ctx(), recorded))
	// Flags win.
	assert.Equal(t, &state.Charts{URL: "oci://other", RunnerVersion: "0.1.0-byod.1", SubstrateVersion: "0.1.3"},
		charts(ctx("--charts-url", "oci://other", "--substrate-version", "0.1.3"), recorded))

	// runner add has no --substrate-version flag and keeps the recorded version.
	set := flag.NewFlagSet("add", flag.ContinueOnError)
	set.String("charts-url", bootstrap.ChartsRepository, "")
	set.String("runner-chart-version", bootstrap.DefaultRunnerVersion, "")
	require.NoError(t, set.Parse(nil))
	assert.Equal(t, recorded.Charts, charts(cli.NewContext(nil, set, nil), recorded))
}

func TestDevboxes(t *testing.T) {
	assert.Equal(t, "1 devbox", bootstrap.Devboxes(1))
	assert.Equal(t, "up to 5 devboxes", bootstrap.Devboxes(5))
}
