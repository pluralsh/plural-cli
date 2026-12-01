package bootstrap_test

import (
	"context"
	"errors"
	"testing"

	gqlclientv2 "github.com/gqlgo/gqlgenc/clientv2"
	consoleclient "github.com/pluralsh/console/go/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2/gqlerror"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/client-go/kubernetes/fake"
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
	return &bootstrap.Bootstrapper{Console: client, Kube: fake.NewClientset(), Agent: agent}, client, agent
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

		c, token, reinstall, err := b.EnsureCluster(handle, "uid-1", "", project)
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

		c, token, reinstall, err := b.EnsureCluster(handle, "uid-1", "", project)
		require.NoError(t, err)
		assert.Equal(t, "c1", c.ID)
		assert.True(t, c.Created)
		assert.Equal(t, "tok", token)
		assert.False(t, reinstall)
	})

	t.Run("adopts this machine's registration from before the UID was recorded", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		handle := "devbox-orin-abc123"
		client.On("GetCluster", (*string)(nil), &handle).Return(existing(func(c *consoleclient.ClusterFragment) {
			c.Metadata = map[string]any{"other": "kept"}
		}), nil)
		client.On("UpdateCluster", "c1", mock.MatchedBy(func(a consoleclient.ClusterUpdateAttributes) bool {
			return a.Metadata != nil && *a.Metadata == `{"other":"kept","plural.sh/devbox-cluster-uid":"uid-1"}`
		})).Return(&consoleclient.UpdateCluster{}, nil)
		id := "c1"
		client.On("GetDeployToken", &id, (*string)(nil)).Return("tok", nil)

		c, _, _, err := b.EnsureCluster(handle, "uid-1", "c1", project)
		require.NoError(t, err)
		assert.Equal(t, "c1", c.ID)

		// Without this machine's record of it, the same registration is another device's.
		b2, client2, _ := newBootstrapper(t)
		client2.On("GetCluster", (*string)(nil), &handle).Return(existing(func(c *consoleclient.ClusterFragment) { c.Metadata = nil }), nil)
		_, _, _, err = b2.EnsureCluster(handle, "uid-1", "", project)
		assert.ErrorContains(t, err, "belongs to another device")
	})

	t.Run("reinstalls the agent of a registration that never connected", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		handle := "devbox-orin-abc123"
		client.On("GetCluster", (*string)(nil), &handle).Return(existing(func(c *consoleclient.ClusterFragment) { c.PingedAt = nil }), nil)
		id := "c1"
		client.On("GetDeployToken", &id, (*string)(nil)).Return("tok", nil)

		_, _, reinstall, err := b.EnsureCluster(handle, "uid-1", "", project)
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

			_, _, _, err := b.EnsureCluster(handle, "uid-1", "", project)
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

	r, err := b.EnsureRunner(cluster, runner(), "0.1.0", nil)
	require.NoError(t, err)
	assert.Equal(t, "s1", r.ServiceID)
	assert.Equal(t, "microvm", r.SandboxClass)
	assert.Equal(t, int32(2), r.MaxInstances)
}

func TestEnsureRunnerKeepsAnExistingServicesSizes(t *testing.T) {
	b, client, _ := newBootstrapper(t)
	cluster := &state.Cluster{ID: "c1", Handle: "devbox-orin-abc123"}
	name := "devbox-runner-default"
	client.On("GetClusterService", (*string)(nil), &name, &cluster.Handle).Return(&consoleclient.ServiceDeploymentExtended{ID: "s1"}, nil)

	// A retry with other sizing keeps what the service was created with.
	previous := &state.Runner{Name: "default", SandboxClass: "gvisor", WorkerCPU: "2", WorkerMemory: "4224Mi", MaxInstances: 1}
	r, err := b.EnsureRunner(cluster, runner(), "0.1.0", previous)
	require.NoError(t, err)
	assert.Equal(t, &state.Runner{Name: "default", ServiceID: "s1", SandboxClass: "gvisor", WorkerCPU: "2", WorkerMemory: "4224Mi", MaxInstances: 1}, r)
	client.AssertNotCalled(t, "CreateClusterService", mock.Anything, mock.Anything, mock.Anything)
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

	_, err := b.EnsureRunner(cluster, runner(), "0.1.0", nil)
	require.NoError(t, err)
	_, err = b.EnsureSubstrate(&state.Project{ID: "p1", Name: "team"}, "0.1.2")
	require.NoError(t, err)
}

func TestRemoveSubstrateIfLast(t *testing.T) {
	project := &state.Project{ID: "p1", Name: "team"}
	substrate := &state.Substrate{GlobalServiceID: "g1", Name: "devbox-substrate-team"}
	tags := map[string]string{bootstrap.DeviceTagName: bootstrap.DeviceTagValue}

	t.Run("keeps it while another device uses it", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		client.On("ListProjectClusters", "p1", tags).Return([]*consoleclient.ClusterFragment{{ID: "c1", Name: "me"}, {ID: "c2", Name: "other"}}, nil)
		require.NoError(t, b.RemoveSubstrateIfLast(project, substrate, "c1"))
		client.AssertNotCalled(t, "DeleteGlobalService", mock.Anything)
	})

	t.Run("deletes it from the last device", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		client.On("ListProjectClusters", "p1", tags).Return([]*consoleclient.ClusterFragment{{ID: "c1", Name: "me"}}, nil)
		client.On("DeleteGlobalService", "g1").Return(nil)
		require.NoError(t, b.RemoveSubstrateIfLast(project, substrate, "c1"))
	})
}

func TestRemoveProjectOnlyIfCreated(t *testing.T) {
	b, client, _ := newBootstrapper(t)
	assert.True(t, b.RemoveProjectIfCreated(&state.Project{ID: "p1", Name: "team"}), "not ours to delete, nothing to retry")
	client.AssertNotCalled(t, "DeleteProject", mock.Anything)

	// Console refuses while the cluster drains: down keeps the record to retry.
	client.On("DeleteProject", "p2").Return(errors.New("there is an active cluster in this project"))
	assert.False(t, b.RemoveProjectIfCreated(&state.Project{ID: "p2", Name: "mine", Created: true}))

	client.On("DeleteProject", "p3").Return(nil)
	assert.True(t, b.RemoveProjectIfCreated(&state.Project{ID: "p3", Name: "mine", Created: true}))
}

func TestRemoveClusterOnlyIfCreated(t *testing.T) {
	b, client, _ := newBootstrapper(t)
	require.NoError(t, b.RemoveCluster(&state.Cluster{ID: "c1", Handle: "prod-eu"}, false))
	client.AssertNotCalled(t, "DeleteCluster", mock.Anything)
	client.AssertNotCalled(t, "DetachCluster", mock.Anything)

	client.On("DetachCluster", "c2").Return(nil)
	require.NoError(t, b.RemoveCluster(&state.Cluster{ID: "c2", Handle: "devbox-orin-abc123", Created: true}, true))
	client.On("DeleteCluster", "c3").Return(nil)
	require.NoError(t, b.RemoveCluster(&state.Cluster{ID: "c3", Handle: "devbox-orin-def456", Created: true}, false))
}

func TestMarker(t *testing.T) {
	b, _, _ := newBootstrapper(t)
	ctx := context.Background()

	m, err := b.ReadMarker(ctx)
	require.NoError(t, err)
	assert.Nil(t, m)

	want := bootstrap.Marker{ConsoleURL: "https://console.example.com", Project: "team", Cluster: "devbox-orin-abc123"}
	require.NoError(t, b.WriteMarker(ctx, want))
	require.NoError(t, b.WriteMarker(ctx, want))
	m, err = b.ReadMarker(ctx)
	require.NoError(t, err)
	assert.Equal(t, &want, m)

	assert.NoError(t, bootstrap.CheckMarker(m, "https://console.example.com", "team", "devbox-orin-abc123"))
	assert.ErrorContains(t, bootstrap.CheckMarker(m, "https://other.example.com", "team", "devbox-orin-abc123"), "already set up")
	assert.ErrorContains(t, bootstrap.CheckMarker(m, "https://console.example.com", "other", "devbox-orin-abc123"), "already set up")
	// Same Console and project under another name would replace this setup's agent.
	assert.ErrorContains(t, bootstrap.CheckMarker(m, "https://console.example.com", "team", "devbox-other-def456"), "already set up")

	require.NoError(t, b.DeleteMarker(ctx))
	require.NoError(t, b.DeleteMarker(ctx))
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

func TestCheckMarker(t *testing.T) {
	m := &bootstrap.Marker{ConsoleURL: "https://console.example.com", Project: "team", Cluster: "devbox-orin-abc123"}
	assert.NoError(t, bootstrap.CheckMarker(nil, "https://console.example.com", "team", "devbox-orin-abc123"))
	assert.NoError(t, bootstrap.CheckMarker(m, "https://console.example.com", "team", "devbox-orin-abc123"))

	// Only the name differs: point at --name, since down can't run without the lost state.
	assert.ErrorContains(t, bootstrap.CheckMarker(m, "https://console.example.com", "team", "devbox-jetson-abc123"), "--name devbox-orin-abc123")

	// Another project or Console: that setup must be taken down first.
	err := bootstrap.CheckMarker(m, "https://other.example.com", "team", "devbox-orin-abc123")
	assert.ErrorContains(t, err, "run plural devbox down there first")
	assert.NotContains(t, err.Error(), "--name")
	assert.ErrorContains(t, bootstrap.CheckMarker(m, "https://console.example.com", "other", "devbox-orin-abc123"), "down there first")
}
