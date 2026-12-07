package devbox

import (
	"flag"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli"

	"github.com/pluralsh/plural-cli/pkg/devbox/bootstrap"
)

func TestMergeDefaults(t *testing.T) {
	ctx := func(args ...string) *cli.Context {
		set := flag.NewFlagSet("set", flag.ContinueOnError)
		for _, f := range defaultsFlags {
			f.Apply(set)
		}
		require.NoError(t, set.Parse(args))
		return cli.NewContext(nil, set, nil)
	}
	existing := &bootstrap.RunnerDefaults{Agents: []string{"claude"}, Image: "ghcr.io/acme/devbox:1", Memory: "8Gi"}

	// Flags replace what they name and keep the rest.
	got := mergeDefaults(ctx("--agent", "codex", "--agent", "pi", "--disk", "40Gi"), existing)
	assert.Equal(t, bootstrap.RunnerDefaults{Agents: []string{"codex", "pi"}, Image: "ghcr.io/acme/devbox:1", Memory: "8Gi", Disk: "40Gi"}, got)
	assert.Equal(t, []string{"claude"}, existing.Agents, "the saved settings aren't changed in place")

	// With nothing saved yet, or --clear, only the flags count.
	assert.Equal(t, bootstrap.RunnerDefaults{CPU: "4"}, mergeDefaults(ctx("--cpu", "4"), nil))
}
