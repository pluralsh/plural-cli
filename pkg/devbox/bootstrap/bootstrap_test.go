package bootstrap_test

import (
	"context"
	"errors"
	"testing"
	"time"

	gqlclientv2 "github.com/gqlgo/gqlgenc/clientv2"
	consoleclient "github.com/pluralsh/console/go/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2/gqlerror"
	"k8s.io/apimachinery/pkg/api/resource"
	"sigs.k8s.io/yaml"

	"github.com/pluralsh/plural-cli/pkg/devbox/bootstrap"
	"github.com/pluralsh/plural-cli/pkg/devbox/capacity"
	"github.com/pluralsh/plural-cli/pkg/devbox/state"
	"github.com/pluralsh/plural-cli/pkg/test/mocks"
)

// notFound is what Console answers for a missing object.
func notFound() error {
	return &gqlclientv2.ErrorResponse{GqlErrors: &gqlerror.List{{Message: "could not find resource"}}}
}

type fakeAgent struct {
	installed bool
	installs  []string
}

func (a *fakeAgent) Installed() (bool, error) { return a.installed, nil }
func (a *fakeAgent) Install(url, token, clusterID string) error {
	a.installs = append(a.installs, url+"|"+token+"|"+clusterID)
	return nil
}

func newBootstrapper(t *testing.T) (*bootstrap.Bootstrapper, *mocks.ConsoleClient, *fakeAgent) {
	t.Helper()
	client := mocks.NewConsoleClient(t)
	agent := &fakeAgent{}
	return &bootstrap.Bootstrapper{Console: client, Agent: agent}, client, agent
}

func TestEnsureProjectCreatesWithAgentsAllowed(t *testing.T) {
	b, client, _ := newBootstrapper(t)
	client.On("GetProject", "devbox-orin-abc123").Return(nil, notFound())
	client.On("CreateProject", mock.MatchedBy(func(a consoleclient.ProjectAttributes) bool {
		return a.Name == "devbox-orin-abc123" && a.AllowAgents != nil && *a.AllowAgents
	})).Return(&consoleclient.ProjectFragment{ID: "p1", Name: "devbox-orin-abc123"}, nil)

	p, err := b.EnsureProject("devbox-orin-abc123")
	require.NoError(t, err)
	assert.Equal(t, &state.Project{ID: "p1", Name: "devbox-orin-abc123", Created: true}, p)
}

func TestEnsureProjectReusesOneThatAllowsAgents(t *testing.T) {
	b, client, _ := newBootstrapper(t)
	client.On("GetProject", "team").Return(&consoleclient.ProjectFragment{ID: "p1", Name: "team", AllowAgents: new(true)}, nil)

	p, err := b.EnsureProject("team")
	require.NoError(t, err)
	assert.False(t, p.Created)
}

func TestEnsureProjectRefusesOneWithoutAgents(t *testing.T) {
	b, client, _ := newBootstrapper(t)
	client.On("GetProject", "team").Return(&consoleclient.ProjectFragment{ID: "p1", Name: "team"}, nil)

	_, err := b.EnsureProject("team")
	assert.ErrorIs(t, err, bootstrap.ErrAgentsNotAllowed)
}

func TestEnsureProjectExplainsMissingAdmin(t *testing.T) {
	b, client, _ := newBootstrapper(t)
	client.On("GetProject", "team").Return(nil, notFound())
	client.On("CreateProject", mock.Anything).Return(nil, &gqlclientv2.ErrorResponse{GqlErrors: &gqlerror.List{{Message: "only admins can grant agent workloads"}}})

	_, err := b.EnsureProject("team")
	assert.ErrorIs(t, err, bootstrap.ErrAgentsNotAllowed)
	assert.ErrorContains(t, err, "--project team")
}

func TestEnsureCluster(t *testing.T) {
	project := &state.Project{ID: "p1", Name: "team"}

	t.Run("registers a new one with the device tag", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		handle := "devbox-orin-abc123"
		client.On("GetCluster", (*string)(nil), &handle).Return(nil, notFound())
		client.On("CreateCluster", mock.MatchedBy(func(a consoleclient.ClusterAttributes) bool {
			return *a.Handle == handle && *a.ProjectID == "p1" && len(a.Tags) == 1 && a.Tags[0].Name == bootstrap.DeviceTagName && a.Tags[0].Value == bootstrap.DeviceTagValue &&
				a.Metadata != nil && *a.Metadata == `{"plural.sh/devbox-cluster-uid":"uid-1"}`
		})).Return(&consoleclient.CreateCluster{CreateCluster: &consoleclient.CreateCluster_CreateCluster{ID: "c1", DeployToken: new("tok")}}, nil)

		c, token, reinstall, err := b.EnsureCluster(handle, "uid-1", project)
		require.NoError(t, err)
		assert.Equal(t, &state.Cluster{ID: "c1", Handle: handle, Created: true}, c)
		assert.Equal(t, "tok", token)
		assert.True(t, reinstall, "a new registration's agent needs its token")
	})

	deviceTags := []*consoleclient.ClusterTags{{Name: bootstrap.DeviceTagName, Value: bootstrap.DeviceTagValue}}
	existing := func(mutate func(*consoleclient.ClusterFragment)) *consoleclient.ClusterFragment {
		c := &consoleclient.ClusterFragment{ID: "c1", Project: &consoleclient.TinyProjectFragment{ID: "p1"}, Tags: deviceTags, PingedAt: new("2026-12-01T10:00:00Z"),
			Metadata: map[string]any{bootstrap.ClusterUIDMetadata: "uid-1"}}
		if mutate != nil {
			mutate(c)
		}
		return c
	}

	t.Run("reuses a device registration in the same project", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		handle := "devbox-orin-abc123"
		client.On("GetCluster", (*string)(nil), &handle).Return(existing(nil), nil)
		id := "c1"
		client.On("GetDeployToken", &id, (*string)(nil)).Return("tok", nil)

		c, token, reinstall, err := b.EnsureCluster(handle, "uid-1", project)
		require.NoError(t, err)
		assert.Equal(t, "c1", c.ID)
		assert.True(t, c.Created)
		assert.Equal(t, "tok", token)
		assert.False(t, reinstall)
	})

	t.Run("reinstalls the agent of a registration that never connected", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		handle := "devbox-orin-abc123"
		client.On("GetCluster", (*string)(nil), &handle).Return(existing(func(c *consoleclient.ClusterFragment) { c.PingedAt = nil }), nil)
		id := "c1"
		client.On("GetDeployToken", &id, (*string)(nil)).Return("tok", nil)

		_, _, reinstall, err := b.EnsureCluster(handle, "uid-1", project)
		require.NoError(t, err)
		assert.True(t, reinstall)
	})

	for name, tt := range map[string]struct {
		mutate func(*consoleclient.ClusterFragment)
		err    string
	}{
		"refuses one in another project":          {func(c *consoleclient.ClusterFragment) { c.Project.ID = "other" }, "another project"},
		"refuses one being deleted":               {func(c *consoleclient.ClusterFragment) { c.DeletedAt = new("2026-12-01T10:00:00Z") }, "still being deleted"},
		"refuses one plural devbox didn't set up": {func(c *consoleclient.ClusterFragment) { c.Tags = nil }, "wasn't set up by plural devbox"},
		// Another device's registration: sharing it would share its token, and down here would delete it.
		"refuses another device's":              {func(c *consoleclient.ClusterFragment) { c.Metadata[bootstrap.ClusterUIDMetadata] = "uid-2" }, "belongs to another device"},
		"refuses one without a recorded device": {func(c *consoleclient.ClusterFragment) { c.Metadata = nil }, "belongs to another device"},
	} {
		t.Run(name, func(t *testing.T) {
			b, client, _ := newBootstrapper(t)
			handle := "devbox-orin-abc123"
			client.On("GetCluster", (*string)(nil), &handle).Return(existing(tt.mutate), nil)

			_, _, _, err := b.EnsureCluster(handle, "uid-1", project)
			assert.ErrorContains(t, err, tt.err)
			client.AssertNotCalled(t, "GetDeployToken", mock.Anything, mock.Anything)
		})
	}
}

func TestEnsureAgent(t *testing.T) {
	b, client, agent := newBootstrapper(t)
	agent.installed = true
	require.NoError(t, b.EnsureAgent(&state.Cluster{ID: "c1"}, "tok", false))
	assert.Empty(t, agent.installs)
	client.AssertNotCalled(t, "AgentUrl", mock.Anything)

	client.On("ExtUrl").Return("https://console.example.com/ext")
	client.On("AgentUrl", "c1").Return("https://console.example.com/agent", nil)
	// An operator left from an earlier registration is replaced for a new one.
	require.NoError(t, b.EnsureAgent(&state.Cluster{ID: "c1"}, "tok", true))
	assert.Equal(t, []string{"https://console.example.com/agent|tok|c1"}, agent.installs)

	agent.installed = false
	require.NoError(t, b.EnsureAgent(&state.Cluster{ID: "c1"}, "tok", false))
	assert.Len(t, agent.installs, 2)
}

func TestEnsureSubstrate(t *testing.T) {
	project := &state.Project{ID: "p1", Name: "team"}

	t.Run("creates the project's global service", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		client.On("GetGlobalServiceByName", "devbox-substrate-team").Return(nil, nil)
		client.On("CreateGlobalService", mock.MatchedBy(func(a consoleclient.GlobalServiceAttributes) bool {
			tpl := a.Template
			return a.Name == "devbox-substrate-team" && *a.ProjectID == "p1" &&
				a.Tags[0].Name == bootstrap.DeviceTagName && *a.Cascade.Delete &&
				*tpl.Name == bootstrap.SubstrateService && *tpl.Namespace == bootstrap.SubstrateNamespace &&
				*tpl.Helm.URL == bootstrap.ChartsRepository && *tpl.Helm.Chart == "agent-substrate" && *tpl.Helm.Version == "0.1.2"
		})).Return(&consoleclient.GlobalServiceFragment{ID: "g1"}, nil)

		s, err := b.EnsureSubstrate(project, "0.1.2")
		require.NoError(t, err)
		assert.Equal(t, &state.Substrate{GlobalServiceID: "g1", Name: "devbox-substrate-team", Created: true}, s)
	})

	t.Run("reuses another device's without changing it", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		client.On("GetGlobalServiceByName", "devbox-substrate-team").
			Return(&consoleclient.GlobalServiceFragment{ID: "g1", Project: &consoleclient.TinyProjectFragment{ID: "p1"}}, nil)

		s, err := b.EnsureSubstrate(project, "0.1.2")
		require.NoError(t, err)
		assert.False(t, s.Created)
		client.AssertNotCalled(t, "CreateGlobalService", mock.Anything)
	})
}

func TestEnsureRunner(t *testing.T) {
	b, client, _ := newBootstrapper(t)
	cluster := &state.Cluster{ID: "c1", Handle: "devbox-orin-abc123"}
	name := "devbox-runner-default"
	client.On("GetClusterService", (*string)(nil), &name, &cluster.Handle).Return(nil, notFound())
	client.On("CreateClusterService", &cluster.ID, (*string)(nil), mock.MatchedBy(func(a consoleclient.ServiceDeploymentAttributes) bool {
		return a.Name == name && a.Namespace == bootstrap.RunnerNamespace &&
			len(a.Dependencies) == 1 && a.Dependencies[0].Name == bootstrap.SubstrateService &&
			*a.Helm.Chart == "devbox-runner" && *a.Helm.Version == "0.1.0"
	})).Return(&consoleclient.ServiceDeploymentExtended{ID: "s1"}, nil)

	r, err := b.EnsureRunner(cluster, runner(), "0.1.0")
	require.NoError(t, err)
	assert.Equal(t, "s1", r.ServiceID)
	assert.Equal(t, "microvm", r.SandboxClass)
	assert.Equal(t, int32(2), r.MaxInstances)
}

func TestChartsURLOverride(t *testing.T) {
	b, client, _ := newBootstrapper(t)
	b.ChartsURL = "https://charts.example.com"
	cluster := &state.Cluster{ID: "c1", Handle: "devbox-orin-abc123"}
	name := "devbox-runner-default"
	client.On("GetClusterService", (*string)(nil), &name, &cluster.Handle).Return(nil, notFound())
	client.On("CreateClusterService", &cluster.ID, (*string)(nil), mock.MatchedBy(func(a consoleclient.ServiceDeploymentAttributes) bool {
		return *a.Helm.URL == "https://charts.example.com"
	})).Return(&consoleclient.ServiceDeploymentExtended{ID: "s1"}, nil)
	client.On("GetGlobalServiceByName", "devbox-substrate-team").Return(nil, nil)
	client.On("CreateGlobalService", mock.MatchedBy(func(a consoleclient.GlobalServiceAttributes) bool {
		return *a.Template.Helm.URL == "https://charts.example.com"
	})).Return(&consoleclient.GlobalServiceFragment{ID: "g1"}, nil)

	_, err := b.EnsureRunner(cluster, runner(), "0.1.0")
	require.NoError(t, err)
	_, err = b.EnsureSubstrate(&state.Project{ID: "p1", Name: "team"}, "0.1.2")
	require.NoError(t, err)
}

func TestRemoveSubstrateIfLast(t *testing.T) {
	project := &state.Project{ID: "p1", Name: "team"}
	substrate := &state.Substrate{GlobalServiceID: "g1", Name: "devbox-substrate-team", Created: true}
	tags := map[string]string{bootstrap.DeviceTagName: bootstrap.DeviceTagValue}

	t.Run("keeps it while another device uses it", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		client.On("ListProjectClusters", "p1", tags).Return([]*consoleclient.ClusterFragment{{ID: "c1", Name: "me"}, {ID: "c2", Name: "other"}}, nil)
		_, err := b.RemoveSubstrateIfLast(project, substrate, "c1")
		require.NoError(t, err)
		client.AssertNotCalled(t, "DeleteGlobalService", mock.Anything)
	})

	t.Run("deletes it from the last device", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		client.On("ListProjectClusters", "p1", tags).Return([]*consoleclient.ClusterFragment{{ID: "c1", Name: "me"}}, nil)
		client.On("DeleteGlobalService", "g1").Return(nil)
		_, err := b.RemoveSubstrateIfLast(project, substrate, "c1")
		require.NoError(t, err)
	})

	t.Run("keeps one another device created", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		reused := &state.Substrate{GlobalServiceID: "g1", Name: "devbox-substrate-team"}
		removed, err := b.RemoveSubstrateIfLast(project, reused, "c1")
		require.NoError(t, err)
		assert.False(t, removed)
		client.AssertNotCalled(t, "ListProjectClusters", mock.Anything, mock.Anything)
		client.AssertNotCalled(t, "DeleteGlobalService", mock.Anything)
	})
}

func TestRemoveProjectOnlyIfCreated(t *testing.T) {
	b, client, _ := newBootstrapper(t)
	assert.True(t, b.RemoveProjectIfCreated(&state.Project{ID: "p1", Name: "team"}))
	client.AssertNotCalled(t, "DeleteProject", mock.Anything)

	// Console refuses while another device is in it: that's left to the project's last device.
	client.On("DeleteProject", "p2").Return(errors.New("there is an active cluster in this project"))
	assert.False(t, b.RemoveProjectIfCreated(&state.Project{ID: "p2", Name: "mine", Created: true}))

	client.On("DeleteProject", "p3").Return(nil)
	assert.True(t, b.RemoveProjectIfCreated(&state.Project{ID: "p3", Name: "mine", Created: true}))
	client.AssertCalled(t, "DeleteProject", "p3")
}

func TestRemoveCluster(t *testing.T) {
	ctx := context.Background()

	t.Run("leaves one plural devbox didn't register", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		gone, err := b.RemoveCluster(ctx, &state.Cluster{ID: "c1", Handle: "prod-eu"}, false, time.Second)
		require.NoError(t, err)
		assert.True(t, gone)
		client.AssertNotCalled(t, "DeleteCluster", mock.Anything)
		client.AssertNotCalled(t, "DetachCluster", mock.Anything)
	})

	t.Run("detaches one about to be purged", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		client.On("DetachCluster", "c2").Return(nil)
		gone, err := b.RemoveCluster(ctx, &state.Cluster{ID: "c2", Handle: "devbox-orin-abc123", Created: true}, true, time.Second)
		require.NoError(t, err)
		assert.True(t, gone)
	})

	t.Run("deletes one and waits until Console has removed it", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		id := "c3"
		client.On("GetCluster", &id, (*string)(nil)).Return(&consoleclient.ClusterFragment{ID: id}, nil).Once()
		client.On("DeleteCluster", "c3").Return(nil)
		client.On("GetCluster", &id, (*string)(nil)).Return(nil, notFound())
		gone, err := b.RemoveCluster(ctx, &state.Cluster{ID: id, Handle: "devbox-orin-def456", Created: true}, false, time.Minute)
		require.NoError(t, err)
		assert.True(t, gone)
	})

	t.Run("reports one still being removed without deleting it again", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		id := "c4"
		client.On("GetCluster", &id, (*string)(nil)).Return(&consoleclient.ClusterFragment{ID: id, DeletedAt: new("2026-12-01T10:00:00Z")}, nil)
		gone, err := b.RemoveCluster(ctx, &state.Cluster{ID: id, Handle: "devbox-orin-ghi789", Created: true}, false, 50*time.Millisecond)
		require.NoError(t, err)
		assert.False(t, gone)
		client.AssertNotCalled(t, "DeleteCluster", mock.Anything)
	})

	t.Run("reports Console errors while waiting instead of timing out", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		id := "c5"
		client.On("GetCluster", &id, (*string)(nil)).Return(&consoleclient.ClusterFragment{ID: id, DeletedAt: new("2026-12-01T10:00:00Z")}, nil).Once()
		client.On("GetCluster", &id, (*string)(nil)).Return(nil, errors.New("unauthorized"))
		gone, err := b.RemoveCluster(ctx, &state.Cluster{ID: id, Handle: "devbox-orin-jkl012", Created: true}, false, time.Minute)
		assert.ErrorContains(t, err, "unauthorized")
		assert.False(t, gone)
	})
}

func runner() bootstrap.Runner {
	return bootstrap.Runner{
		Name:    "default",
		Sandbox: "microvm",
		Agents:  []string{"codex", "claude"},
		Plan: capacity.Plan{
			InstanceCPU: resource.MustParse("2"), InstanceMemory: resource.MustParse("4Gi"), InstanceDisk: resource.MustParse("20Gi"),
			WorkerCPU: resource.MustParse("4"), WorkerMemory: resource.MustParse("8776Mi"), MaxInstances: 2,
		},
	}
}

func TestRunnerValues(t *testing.T) {
	out, err := bootstrap.RunnerValues(runner())
	require.NoError(t, err)

	var values struct {
		Name   string            `json:"name"`
		Labels map[string]string `json:"labels"`
		Spec   struct {
			Agents []struct {
				Type    string `json:"type"`
				Default bool   `json:"default"`
			} `json:"agents"`
			Resources  map[string]string `json:"resources"`
			Home       map[string]string `json:"home"`
			WorkerPool struct {
				SandboxClass string                       `json:"sandboxClass"`
				Replicas     int                          `json:"replicas"`
				MaxInstances int                          `json:"maxInstances"`
				Resources    map[string]map[string]string `json:"resources"`
			} `json:"workerPool"`
		} `json:"spec"`
	}
	require.NoError(t, yaml.UnmarshalStrict([]byte(out), &values, yaml.DisallowUnknownFields), out)
	assert.Equal(t, "default", values.Name)
	assert.Equal(t, bootstrap.DeviceTagValue, values.Labels[bootstrap.DeviceTagName])
	assert.Equal(t, map[string]string{"cpu": "2", "memory": "4Gi", "disk": "20Gi"}, values.Spec.Resources)
	assert.Equal(t, "codex", values.Spec.Agents[0].Type)
	assert.True(t, values.Spec.Agents[0].Default)
	assert.False(t, values.Spec.Agents[1].Default)
	assert.Equal(t, "Snapshot", values.Spec.Home["storage"])
	assert.Equal(t, "microvm", values.Spec.WorkerPool.SandboxClass)
	assert.Equal(t, 1, values.Spec.WorkerPool.Replicas)
	assert.Equal(t, 2, values.Spec.WorkerPool.MaxInstances)
	assert.Equal(t, "8776Mi", values.Spec.WorkerPool.Resources["limits"]["memory"])

	_, err = bootstrap.RunnerValues(bootstrap.Runner{Name: "x"})
	assert.Error(t, err)
}

func TestSubstrateValuesAreDeviceIndependent(t *testing.T) {
	out, err := bootstrap.SubstrateValues()
	require.NoError(t, err)
	var values map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(out), &values))
	assert.Equal(t, map[string]any{"enabled": true, "arches": []any{"amd64", "arm64"}}, values["assetStaging"])
	assert.Equal(t, true, values["sandboxConfigs"].(map[string]any)["microvm"].(map[string]any)["enabled"])
	assert.Equal(t, true, values["sandboxConfigs"].(map[string]any)["gvisor"].(map[string]any)["enabled"])
	assert.Equal(t, true, values["cloudnative-pg"].(map[string]any)["enabled"])

	again, err := bootstrap.SubstrateValues()
	require.NoError(t, err)
	assert.Equal(t, out, again)
}
