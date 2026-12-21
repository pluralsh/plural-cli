package devbox

import (
	"flag"
	"io"
	"os"
	"testing"

	consoleclient "github.com/pluralsh/console/go/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli"

	"github.com/pluralsh/plural-cli/pkg/devbox/bootstrap"
	"github.com/pluralsh/plural-cli/pkg/devbox/kubeconfig"
	"github.com/pluralsh/plural-cli/pkg/devbox/state"
	"github.com/pluralsh/plural-cli/pkg/test/mocks"
)

func runnerTagged() *consoleclient.ClusterFragment {
	return &consoleclient.ClusterFragment{ID: "c1", Tags: []*consoleclient.ClusterTags{
		{Name: bootstrap.DeviceTagName, Value: bootstrap.DeviceTagValue},
		{Name: bootstrap.RunnerTagName, Value: bootstrap.RunnerTagValue},
	}}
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

func TestForgetExistingDevice(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("devbox refuses root")
	}
	t.Setenv("HOME", t.TempDir())
	flags := flag.NewFlagSet("down", flag.ContinueOnError)
	flags.Bool("forget", true, "")
	flags.Bool("yes", true, "")
	flags.Bool("purge", false, "")
	ctx := cli.NewContext(nil, flags, nil)
	p := &Plural{}
	for _, st := range []*state.State{
		{Mode: state.ModeK3s},
		{Mode: state.ModeExisting, Cluster: &state.Cluster{Handle: "registered"}},
		{Mode: state.ModeExisting, Project: &state.Project{Name: "partial"}},
		{Mode: state.ModeExisting, PendingRunners: []string{"default"}},
	} {
		require.NoError(t, st.Save())
		require.ErrorContains(t, p.handleDown(ctx), "--forget requires")
	}
	path, err := kubeconfig.Path()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte("fixture"), 0600))
	st := &state.State{Mode: state.ModeExisting, Kubeconfig: path}
	require.NoError(t, st.Save())
	require.NoError(t, flags.Set("purge", "true"))
	require.ErrorContains(t, p.handleDown(ctx), "--forget requires")
	require.FileExists(t, path)
	require.NoError(t, flags.Set("purge", "false"))
	require.NoError(t, p.handleDown(ctx))
	require.NoFileExists(t, path)
	got, err := state.Load()
	require.NoError(t, err)
	require.Nil(t, got)
}
