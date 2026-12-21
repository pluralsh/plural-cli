package devbox

import (
	"io"
	"testing"

	consoleclient "github.com/pluralsh/console/go/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/pluralsh/plural-cli/pkg/devbox/bootstrap"
	"github.com/pluralsh/plural-cli/pkg/devbox/state"
	"github.com/pluralsh/plural-cli/pkg/test/mocks"
)

func runnerTagged() *consoleclient.ClusterFragment {
	return &consoleclient.ClusterFragment{ID: "c1", Tags: []*consoleclient.ClusterTags{
		{Name: bootstrap.DeviceTagName, Value: bootstrap.DeviceTagValue},
		{Name: bootstrap.RunnerTagName, Value: bootstrap.RunnerTagValue},
	}}
}

func TestDownGuidance(t *testing.T) {
	k3s := downGuidance(&state.State{Mode: state.ModeK3s, AgentInstalled: true})
	existing := downGuidance(&state.State{Mode: state.ModeExisting, AgentInstalled: true})
	unowned := downGuidance(&state.State{Mode: state.ModeExisting})

	for _, msg := range []string{k3s, existing, unowned} {
		assert.Contains(t, msg, "deployment operator")
		assert.Contains(t, msg, "pingCluster")
		assert.Contains(t, msg, "ate-system")
		assert.Contains(t, msg, "hook pods")
		assert.Contains(t, msg, "CRDs")
		assert.Contains(t, msg, "plural devbox down --purge")
	}
	assert.Contains(t, k3s, "delete the CLI's k3s cluster")
	for _, msg := range []string{existing, unowned} {
		assert.Contains(t, msg, "keeps your existing cluster")
		assert.NotContains(t, msg, "delete")
	}
	assert.Contains(t, existing, "uninstall this setup's deployment operator")
	assert.NotContains(t, unowned, "uninstall")

	// An interrupted up may not have set up a cluster yet.
	partial := downGuidance(&state.State{})
	assert.Contains(t, partial, "remove the local devbox files")
	assert.NotContains(t, partial, "cluster")
}

func TestRemoveRunners(t *testing.T) {
	cluster := &state.Cluster{ID: "c1", Handle: "devbox-me", Created: true}

	t.Run("an interrupted up: untags the cluster and waits for the default runner", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		client := mocks.NewConsoleClient(t)
		client.On("GetCluster", &cluster.ID, (*string)(nil)).Return(runnerTagged(), nil)
		client.On("UpdateCluster", "c1", mock.Anything).Return(&consoleclient.UpdateCluster{}, nil)
		b := &bootstrap.Bootstrapper{Console: client, Out: io.Discard}

		st := &state.State{Cluster: cluster}
		require.NoError(t, removeRunners(b, st))
		assert.Equal(t, []string{bootstrap.DefaultRunnerName}, st.PendingRunners)
		client.AssertNotCalled(t, "DeleteClusterService", mock.Anything)
	})

	t.Run("untags the cluster, then deletes the runners runner add created", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		client := mocks.NewConsoleClient(t)
		var calls []string
		client.On("GetCluster", &cluster.ID, (*string)(nil)).Return(runnerTagged(), nil)
		client.On("UpdateCluster", "c1", mock.Anything).Run(func(mock.Arguments) { calls = append(calls, "untag") }).
			Return(&consoleclient.UpdateCluster{}, nil)
		client.On("DeleteClusterService", mock.Anything).Run(func(args mock.Arguments) { calls = append(calls, args.String(0)) }).
			Return(&consoleclient.DeleteServiceDeployment{}, nil)
		b := &bootstrap.Bootstrapper{Console: client, Out: io.Discard}

		st := &state.State{Cluster: cluster, Runners: []state.Runner{
			{Name: bootstrap.DefaultRunnerName, Catalog: true},
			{Name: "frontend", ServiceID: "svc-frontend"},
		}}
		require.NoError(t, removeRunners(b, st))
		assert.Equal(t, []string{"untag", "svc-frontend"}, calls)
		assert.Empty(t, st.Runners)
		assert.ElementsMatch(t, []string{bootstrap.DefaultRunnerName, "frontend"}, st.PendingRunners)
	})

	t.Run("leaves a registration it didn't make", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		client := mocks.NewConsoleClient(t)
		b := &bootstrap.Bootstrapper{Console: client, Out: io.Discard}

		st := &state.State{Cluster: &state.Cluster{ID: "c1", Handle: "theirs"}}
		require.NoError(t, removeRunners(b, st))
		assert.Empty(t, st.PendingRunners)
		client.AssertNotCalled(t, "GetCluster", mock.Anything, mock.Anything)
	})
}
