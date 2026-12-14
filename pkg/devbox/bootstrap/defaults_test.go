package bootstrap_test

import (
	"encoding/json"
	"testing"

	consoleclient "github.com/pluralsh/console/go/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/pluralsh/plural-cli/pkg/devbox/bootstrap"
	"github.com/pluralsh/plural-cli/pkg/devbox/state"
	"github.com/pluralsh/plural-cli/pkg/test/mocks"
)

func TestRunnerDefaults(t *testing.T) {
	project := &state.Project{ID: "p1", Name: "team"}
	context := func(projectID string, config map[string]any) *consoleclient.ServiceContextFragment {
		return &consoleclient.ServiceContextFragment{
			Name: "devbox-runner-defaults-p1", Configuration: config,
			Project: &consoleclient.TinyProjectFragment{ID: projectID, Name: "team"},
		}
	}

	t.Run("none yet", func(t *testing.T) {
		client := mocks.NewConsoleClient(t)
		client.On("GetServiceContext", "devbox-runner-defaults-p1").Return(nil, notFound())
		d, err := (&bootstrap.Bootstrapper{Console: client}).RunnerDefaults(project)
		require.NoError(t, err)
		assert.Nil(t, d)
	})

	t.Run("reads the project's", func(t *testing.T) {
		client := mocks.NewConsoleClient(t)
		client.On("GetServiceContext", "devbox-runner-defaults-p1").Return(context("p1", map[string]any{
			"agents": []any{"codex", "claude"}, "image": "ghcr.io/acme/devbox:1", "memory": "8Gi",
		}), nil)
		d, err := (&bootstrap.Bootstrapper{Console: client}).RunnerDefaults(project)
		require.NoError(t, err)
		assert.Equal(t, &bootstrap.RunnerDefaults{Agents: []string{"codex", "claude"}, Image: "ghcr.io/acme/devbox:1", Memory: "8Gi"}, d)
	})

	t.Run("refuses another project's context of the same name", func(t *testing.T) {
		client := mocks.NewConsoleClient(t)
		client.On("GetServiceContext", "devbox-runner-defaults-p1").Return(context("other", map[string]any{"memory": "8Gi"}), nil)
		_, err := (&bootstrap.Bootstrapper{Console: client}).RunnerDefaults(project)
		assert.ErrorContains(t, err, "doesn't belong to project team")
	})

	t.Run("refuses an invalid size", func(t *testing.T) {
		client := mocks.NewConsoleClient(t)
		client.On("GetServiceContext", "devbox-runner-defaults-p1").Return(context("p1", map[string]any{"cpu": "0"}), nil)
		_, err := (&bootstrap.Bootstrapper{Console: client}).RunnerDefaults(project)
		assert.ErrorContains(t, err, "cpu must be more than zero")
	})

	t.Run("refuses an unknown agent", func(t *testing.T) {
		client := mocks.NewConsoleClient(t)
		client.On("GetServiceContext", "devbox-runner-defaults-p1").Return(context("p1", map[string]any{"agents": []any{"claud"}}), nil)
		_, err := (&bootstrap.Bootstrapper{Console: client}).RunnerDefaults(project)
		assert.ErrorContains(t, err, `unknown agent "claud"`)
	})

	t.Run("won't save over another project's context of the same name", func(t *testing.T) {
		client := mocks.NewConsoleClient(t)
		client.On("GetServiceContext", "devbox-runner-defaults-p1").Return(context("other", map[string]any{"agents": "not a list"}), nil)
		err := (&bootstrap.Bootstrapper{Console: client}).SaveRunnerDefaults(project, bootstrap.RunnerDefaults{Memory: "8Gi"})
		assert.ErrorContains(t, err, "doesn't belong to project team")
		client.AssertNotCalled(t, "SaveServiceContext", mock.Anything, mock.Anything)
	})

	t.Run("saves them in the project", func(t *testing.T) {
		client := mocks.NewConsoleClient(t)
		// The old settings don't need to decode: saving replaces them.
		client.On("GetServiceContext", "devbox-runner-defaults-p1").Return(context("p1", map[string]any{"agents": "not a list"}), nil).Once()
		client.On("SaveServiceContext", "devbox-runner-defaults-p1", mock.MatchedBy(func(a consoleclient.ServiceContextAttributes) bool {
			var got bootstrap.RunnerDefaults
			return a.ProjectID != nil && *a.ProjectID == "p1" && a.Configuration != nil &&
				json.Unmarshal([]byte(*a.Configuration), &got) == nil && got.Disk == "40Gi" && len(got.Agents) == 1
		})).Return(&consoleclient.ServiceContextFragment{}, nil)
		err := (&bootstrap.Bootstrapper{Console: client}).SaveRunnerDefaults(project, bootstrap.RunnerDefaults{Agents: []string{"pi"}, Disk: "40Gi"})
		require.NoError(t, err)

		assert.ErrorContains(t, (&bootstrap.Bootstrapper{Console: client}).SaveRunnerDefaults(project, bootstrap.RunnerDefaults{Memory: "lots"}), "memory")
		assert.ErrorContains(t, (&bootstrap.Bootstrapper{Console: client}).SaveRunnerDefaults(project, bootstrap.RunnerDefaults{Agents: []string{"claud"}}), "unknown agent")
	})
}
