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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/json"
	dynamicfake "k8s.io/client-go/dynamic/fake"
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

func catalogProject(client *mocks.ConsoleClient, name string, allowAgents bool, globals ...string) {
	client.On("GetProject", name).Return(&consoleclient.ProjectFragment{ID: "p-" + name, Name: name, AllowAgents: new(allowAgents)}, nil).Maybe()
	for _, global := range []string{"devbox-substrate-" + name, "devbox-runner-" + name} {
		var fragment *consoleclient.GlobalServiceFragment
		for _, g := range globals {
			if g == global {
				fragment = &consoleclient.GlobalServiceFragment{ID: "g-" + global, Name: global, Project: &consoleclient.TinyProjectFragment{ID: "p-" + name}}
			}
		}
		client.On("GetGlobalServiceByName", global).Return(fragment, nil).Maybe()
	}
}

func TestDeviceProject(t *testing.T) {
	t.Run("takes a project the catalog set up", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		catalogProject(client, "team", true, "devbox-substrate-team", "devbox-runner-team")

		p, s, err := b.DeviceProject("team")
		require.NoError(t, err)
		assert.Equal(t, &state.Project{ID: "p-team", Name: "team"}, p)
		assert.Equal(t, &state.Substrate{GlobalServiceID: "g-devbox-substrate-team", Name: "devbox-substrate-team"}, s)
	})

	for name, tt := range map[string]struct {
		allowAgents bool
		globals     []string
		err         string
	}{
		"refuses one without agents":                    {false, []string{"devbox-substrate-team", "devbox-runner-team"}, "doesn't allow agent workloads"},
		"refuses one without the runner global service": {true, []string{"devbox-substrate-team"}, "no global service devbox-runner-team"},
		"refuses one without Substrate":                 {true, []string{"devbox-runner-team"}, "no global service devbox-substrate-team"},
	} {
		t.Run(name, func(t *testing.T) {
			b, client, _ := newBootstrapper(t)
			catalogProject(client, "team", tt.allowAgents, tt.globals...)

			_, _, err := b.DeviceProject("team")
			assert.ErrorIs(t, err, bootstrap.ErrNotDeviceProject)
			assert.ErrorContains(t, err, tt.err)
			assert.ErrorContains(t, err, "service catalog")
		})
	}

	t.Run("refuses a missing project", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		client.On("GetProject", "team").Return(nil, notFound())

		_, _, err := b.DeviceProject("team")
		assert.ErrorIs(t, err, bootstrap.ErrNotDeviceProject)
	})

	t.Run("refuses another project's global service", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		client.On("GetProject", "team").Return(&consoleclient.ProjectFragment{ID: "p-team", Name: "team", AllowAgents: new(true)}, nil)
		client.On("GetGlobalServiceByName", "devbox-substrate-team").
			Return(&consoleclient.GlobalServiceFragment{ID: "g1", Project: &consoleclient.TinyProjectFragment{ID: "other"}}, nil)

		_, _, err := b.DeviceProject("team")
		assert.ErrorContains(t, err, "belongs to another project")
	})
}

func TestDeviceProjects(t *testing.T) {
	b, client, _ := newBootstrapper(t)
	client.On("ListProjects").Return([]*consoleclient.ProjectFragment{
		{ID: "p-team", Name: "team", AllowAgents: new(true)},
		{ID: "p-old", Name: "old", AllowAgents: new(true)},
		{ID: "p-apps", Name: "apps"},
	}, nil)
	catalogProject(client, "team", true, "devbox-substrate-team", "devbox-runner-team")
	catalogProject(client, "old", true, "devbox-substrate-old")

	names, err := b.DeviceProjects()
	require.NoError(t, err)
	assert.Equal(t, []string{"team"}, names)
}

func tagsOf(attrs []*consoleclient.TagAttributes) map[string]string {
	out := map[string]string{}
	for _, t := range attrs {
		out[t.Name] = t.Value
	}
	return out
}

func TestEnsureCluster(t *testing.T) {
	project := &state.Project{ID: "p1", Name: "team"}
	runner := bootstrap.DeviceRunner{SandboxClass: "microvm", CPU: "2", Memory: "4Gi", Disk: "20Gi", WorkerCPU: "6", WorkerMemory: "12Gi", MaxInstances: 3, DiskSize: "200Gi"}
	deviceAndRunner := map[string]string{bootstrap.DeviceTagName: bootstrap.DeviceTagValue, bootstrap.RunnerTagName: bootstrap.RunnerTagValue}

	t.Run("registers a new one with the tags and the runner's sizes from the start", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		handle := "devbox-orin-abc123"
		client.On("GetCluster", (*string)(nil), &handle).Return(nil, notFound())
		client.On("CreateCluster", mock.MatchedBy(func(a consoleclient.ClusterAttributes) bool {
			return *a.Handle == handle && *a.ProjectID == "p1" && assert.ObjectsAreEqual(deviceAndRunner, tagsOf(a.Tags)) &&
				a.Metadata != nil && assert.JSONEq(t, `{"plural.sh/devbox-cluster-uid":"uid-1","devbox":{"runner":{"sandboxClass":"microvm","cpu":"2","memory":"4Gi",`+
				`"disk":"20Gi","workerCPU":"6","workerMemory":"12Gi","maxInstances":3,"diskSize":"200Gi"}}}`, *a.Metadata)
		})).Return(&consoleclient.CreateCluster{CreateCluster: &consoleclient.CreateCluster_CreateCluster{ID: "c1", DeployToken: new("tok")}}, nil)

		c, token, reinstall, err := b.EnsureCluster(handle, "uid-1", project, runner)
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

	t.Run("reuses a device registration in the same project, updating its sizes and keeping the rest", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		handle := "devbox-orin-abc123"
		client.On("GetCluster", (*string)(nil), &handle).Return(existing(func(c *consoleclient.ClusterFragment) {
			c.Tags = append(c.Tags, &consoleclient.ClusterTags{Name: "team", Value: "ml"})
			c.Metadata["owner"] = "ana"
			c.Metadata["devbox"] = map[string]any{"note": "kept", "runner": map[string]any{"sandboxClass": "microvm", "cpu": "1"}}
		}), nil)
		client.On("UpdateCluster", "c1", mock.MatchedBy(func(a consoleclient.ClusterUpdateAttributes) bool {
			want := map[string]string{"team": "ml"}
			for k, v := range deviceAndRunner {
				want[k] = v
			}
			return assert.ObjectsAreEqual(want, tagsOf(a.Tags)) && a.Metadata != nil &&
				assert.JSONEq(t, `{"plural.sh/devbox-cluster-uid":"uid-1","owner":"ana","devbox":{"note":"kept","runner":{"sandboxClass":"microvm","cpu":"2",`+
					`"memory":"4Gi","disk":"20Gi","workerCPU":"6","workerMemory":"12Gi","maxInstances":3,"diskSize":"200Gi"}}}`, *a.Metadata)
		})).Return(&consoleclient.UpdateCluster{}, nil)
		id := "c1"
		client.On("GetDeployToken", &id, (*string)(nil)).Return("tok", nil)

		c, token, reinstall, err := b.EnsureCluster(handle, "uid-1", project, runner)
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
		client.On("UpdateCluster", "c1", mock.Anything).Return(&consoleclient.UpdateCluster{}, nil)
		id := "c1"
		client.On("GetDeployToken", &id, (*string)(nil)).Return("tok", nil)

		_, _, reinstall, err := b.EnsureCluster(handle, "uid-1", project, runner)
		require.NoError(t, err)
		assert.True(t, reinstall)
	})

	t.Run("refuses to change the default runner's sandbox", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		handle := "devbox-orin-abc123"
		client.On("GetCluster", (*string)(nil), &handle).Return(existing(func(c *consoleclient.ClusterFragment) {
			c.Metadata["devbox"] = map[string]any{"runner": map[string]any{"sandboxClass": "gvisor"}}
		}), nil)

		_, _, _, err := b.EnsureCluster(handle, "uid-1", project, runner)
		assert.ErrorContains(t, err, "can't change to microvm")
		client.AssertNotCalled(t, "UpdateCluster", mock.Anything, mock.Anything)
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

			_, _, _, err := b.EnsureCluster(handle, "uid-1", project, runner)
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

func TestDetachRunner(t *testing.T) {
	cluster := &state.Cluster{ID: "c1", Handle: "devbox-orin-abc123"}

	t.Run("removes only the runner tag", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		client.On("GetCluster", &cluster.ID, (*string)(nil)).Return(&consoleclient.ClusterFragment{ID: "c1", Tags: []*consoleclient.ClusterTags{
			{Name: bootstrap.DeviceTagName, Value: bootstrap.DeviceTagValue}, {Name: bootstrap.RunnerTagName, Value: bootstrap.RunnerTagValue}, {Name: "team", Value: "ml"},
		}}, nil)
		client.On("UpdateCluster", "c1", mock.MatchedBy(func(a consoleclient.ClusterUpdateAttributes) bool {
			return a.Metadata == nil && assert.ObjectsAreEqual(map[string]string{bootstrap.DeviceTagName: bootstrap.DeviceTagValue, "team": "ml"}, tagsOf(a.Tags))
		})).Return(&consoleclient.UpdateCluster{}, nil)

		untagged, err := b.DetachRunner(cluster)
		require.NoError(t, err)
		assert.True(t, untagged)
	})

	t.Run("keeps the device tag, so the tag list is never empty", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		client.On("GetCluster", &cluster.ID, (*string)(nil)).Return(&consoleclient.ClusterFragment{ID: "c1", Tags: []*consoleclient.ClusterTags{
			{Name: bootstrap.RunnerTagName, Value: bootstrap.RunnerTagValue},
		}}, nil)
		client.On("UpdateCluster", "c1", mock.MatchedBy(func(a consoleclient.ClusterUpdateAttributes) bool {
			return assert.ObjectsAreEqual(map[string]string{bootstrap.DeviceTagName: bootstrap.DeviceTagValue}, tagsOf(a.Tags))
		})).Return(&consoleclient.UpdateCluster{}, nil)

		untagged, err := b.DetachRunner(cluster)
		require.NoError(t, err)
		assert.True(t, untagged)
	})

	t.Run("does nothing for an untagged or missing cluster", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		client.On("GetCluster", &cluster.ID, (*string)(nil)).Return(&consoleclient.ClusterFragment{ID: "c1", Tags: []*consoleclient.ClusterTags{
			{Name: bootstrap.DeviceTagName, Value: bootstrap.DeviceTagValue},
		}}, nil).Once()
		untagged, err := b.DetachRunner(cluster)
		require.NoError(t, err)
		assert.False(t, untagged)

		client.On("GetCluster", &cluster.ID, (*string)(nil)).Return(nil, notFound()).Once()
		untagged, err = b.DetachRunner(cluster)
		require.NoError(t, err)
		assert.False(t, untagged)
		client.AssertNotCalled(t, "UpdateCluster", mock.Anything, mock.Anything)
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

	r, err := b.EnsureRunner(t.Context(), nil, cluster, runner(), "0.1.0", true)
	require.NoError(t, err)
	assert.Equal(t, "s1", r.ServiceID)
	assert.Equal(t, "microvm", r.SandboxClass)
	assert.Equal(t, int32(2), r.MaxInstances)
	assert.True(t, r.DiskBudgetConfirmedOnWSL)
}

func appliedRunner(t *testing.T, r bootstrap.Runner, owner string) *unstructured.Unstructured {
	t.Helper()
	values, err := bootstrap.RunnerValues(r)
	require.NoError(t, err)
	data, err := yaml.YAMLToJSON([]byte(values))
	require.NoError(t, err)
	obj := &unstructured.Unstructured{}
	require.NoError(t, json.Unmarshal(data, &obj.Object))
	obj.SetAPIVersion("deployments.plural.sh/v1alpha1")
	obj.SetKind("DevboxRunner")
	obj.SetName(r.Name)
	obj.SetUID("runner-uid")
	obj.SetAnnotations(map[string]string{bootstrap.OwningInventoryAnnotation: owner})
	return obj
}

func TestEnsureRunnerResumesInterruptedWSLAdd(t *testing.T) {
	b, client, _ := newBootstrapper(t)
	ctx := t.Context()
	device := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	cluster := &state.Cluster{ID: "c1", Handle: "devbox-orin-abc123"}
	name := "devbox-runner-extra"
	plan := runner()
	plan.Name = "extra"
	client.On("GetClusterService", (*string)(nil), &name, &cluster.Handle).Return(nil, notFound()).Once()
	client.On("CreateClusterService", &cluster.ID, (*string)(nil), mock.Anything).
		Return(nil, errors.New("connection lost after creating service")).Once()
	client.On("GetClusterService", (*string)(nil), &name, &cluster.Handle).
		Return(&consoleclient.ServiceDeploymentExtended{
			ID: "s1", Cluster: &consoleclient.BaseClusterFragment{ID: cluster.ID}, Status: consoleclient.ServiceDeploymentStatusSynced,
			Components: []*consoleclient.ServiceDeploymentExtended_Components{{
				Name: plan.Name, Kind: "DevboxRunner", Group: new(bootstrap.DevboxRunners.Group), UID: new("runner-uid"), Synced: true,
			}},
		}, nil).Once()

	record, err := b.EnsureRunner(ctx, device, cluster, plan, "0.1.0", true)
	require.ErrorContains(t, err, "connection lost after creating service")
	require.Nil(t, record)

	_, err = device.Resource(bootstrap.DevboxRunners).Create(ctx, appliedRunner(t, plan, "s1"), metav1.CreateOptions{})
	require.NoError(t, err)
	record, err = b.EnsureRunner(ctx, device, cluster, plan, "0.1.0", true)
	require.NoError(t, err)
	assert.Equal(t, "s1", record.ServiceID)
	assert.Equal(t, "200Gi", record.DiskBudget)
	assert.True(t, record.DiskBudgetConfirmedOnWSL)
	client.AssertNumberOfCalls(t, "CreateClusterService", 1)
}

func TestEnsureRunnerDoesNotRecordUnverifiedWSLBudget(t *testing.T) {
	for _, tc := range []struct {
		name        string
		noObject    bool
		serviceEdit func(*consoleclient.ServiceDeploymentExtended)
		objectEdit  func(*testing.T, *unstructured.Unstructured)
		want        string
	}{
		{name: "not yet applied", noObject: true, want: "wait for the service to sync"},
		{name: "pending service update", want: "Console service is STALE", serviceEdit: func(s *consoleclient.ServiceDeploymentExtended) {
			s.Status = consoleclient.ServiceDeploymentStatusStale
		}},
		{name: "dry run", want: "dry-run mode", serviceEdit: func(s *consoleclient.ServiceDeploymentExtended) {
			s.DryRun = new(true)
		}},
		{name: "unsynced component", want: "until Console reports its applied DevboxRunner is synced", serviceEdit: func(s *consoleclient.ServiceDeploymentExtended) {
			s.Components[0].Synced = false
		}},
		{name: "component for previous object", want: "until Console reports its applied DevboxRunner is synced", serviceEdit: func(s *consoleclient.ServiceDeploymentExtended) {
			s.Components[0].UID = new("old-uid")
		}},
		{name: "wrong cluster", want: "missing its device identity", serviceEdit: func(s *consoleclient.ServiceDeploymentExtended) {
			s.Cluster.ID = "different-cluster"
		}},
		{name: "deleting service", want: "or is being deleted", serviceEdit: func(s *consoleclient.ServiceDeploymentExtended) {
			s.DeletedAt = new("2026-12-18T15:00:00Z")
		}},
		{name: "deleting runner", want: "its DevboxRunner is being deleted", objectEdit: func(t *testing.T, obj *unstructured.Unstructured) {
			obj.SetDeletionTimestamp(new(metav1.Now()))
		}},
		{name: "different owner", want: "not owned by the Console service", objectEdit: func(t *testing.T, obj *unstructured.Unstructured) {
			obj.SetAnnotations(map[string]string{bootstrap.OwningInventoryAnnotation: "another-service"})
		}},
		{name: "missing budget", want: "without a positive disk budget", objectEdit: func(t *testing.T, obj *unstructured.Unstructured) {
			unstructured.RemoveNestedField(obj.Object, "spec", "workerPool", "diskSize")
		}},
		{name: "different budget", want: "applied disk budget of 300Gi and an approved budget of 200Gi", objectEdit: func(t *testing.T, obj *unstructured.Unstructured) {
			require.NoError(t, unstructured.SetNestedField(obj.Object, "300Gi", "spec", "workerPool", "diskSize"))
		}},
		{name: "scales beyond one worker", want: "different sizing", objectEdit: func(t *testing.T, obj *unstructured.Unstructured) {
			require.NoError(t, unstructured.SetNestedField(obj.Object, map[string]any{"maxReplicas": int64(2)}, "spec", "workerPool", "autoscaling"))
		}},
		{name: "block storage", want: "different storage settings", objectEdit: func(t *testing.T, obj *unstructured.Unstructured) {
			require.NoError(t, unstructured.SetNestedField(obj.Object, "Block", "spec", "home", "storage"))
		}},
		{name: "different snapshot capacity", want: "different storage settings", objectEdit: func(t *testing.T, obj *unstructured.Unstructured) {
			require.NoError(t, unstructured.SetNestedField(obj.Object, int64(0), "spec", "workerPool", "suspendedSnapshotsPerInstance"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, client, _ := newBootstrapper(t)
			cluster := &state.Cluster{ID: "c1", Handle: "devbox-orin-abc123"}
			name := "devbox-runner-default"
			plan := runner()
			service := &consoleclient.ServiceDeploymentExtended{
				ID: "s1", Cluster: &consoleclient.BaseClusterFragment{ID: cluster.ID}, Status: consoleclient.ServiceDeploymentStatusHealthy,
				Components: []*consoleclient.ServiceDeploymentExtended_Components{{
					Name: plan.Name, Kind: "DevboxRunner", Group: new(bootstrap.DevboxRunners.Group), UID: new("runner-uid"), Synced: true,
				}},
			}
			if tc.serviceEdit != nil {
				tc.serviceEdit(service)
			}
			client.On("GetClusterService", (*string)(nil), &name, &cluster.Handle).Return(service, nil)
			device := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
			if !tc.noObject {
				obj := appliedRunner(t, plan, "s1")
				if tc.objectEdit != nil {
					tc.objectEdit(t, obj)
				}
				_, err := device.Resource(bootstrap.DevboxRunners).Create(t.Context(), obj, metav1.CreateOptions{})
				require.NoError(t, err)
			}

			record, err := b.EnsureRunner(t.Context(), device, cluster, plan, "0.1.0", true)
			require.ErrorContains(t, err, tc.want)
			assert.Nil(t, record)

			record, err = b.EnsureRunner(t.Context(), nil, cluster, plan, "0.1.0", false)
			require.NoError(t, err)
			assert.Equal(t, "s1", record.ServiceID)
			assert.False(t, record.DiskBudgetConfirmedOnWSL)
		})
	}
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

	_, err := b.EnsureRunner(t.Context(), nil, cluster, runner(), "0.1.0", false)
	require.NoError(t, err)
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

func TestClusterGone(t *testing.T) {
	cluster := &state.Cluster{ID: "c1", Handle: "devbox-orin-abc123", Created: true}

	t.Run("gone once Console no longer has the cluster", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		client.On("GetCluster", &cluster.ID, (*string)(nil)).Return(nil, notFound())
		gone, err := b.ClusterGone(cluster)
		require.NoError(t, err)
		assert.True(t, gone)
	})

	t.Run("not gone while Console has it", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		client.On("GetCluster", &cluster.ID, (*string)(nil)).Return(&consoleclient.ClusterFragment{ID: cluster.ID}, nil)
		gone, err := b.ClusterGone(cluster)
		require.NoError(t, err)
		assert.False(t, gone)
	})

	t.Run("reports Console errors", func(t *testing.T) {
		b, client, _ := newBootstrapper(t)
		client.On("GetCluster", &cluster.ID, (*string)(nil)).Return(nil, errors.New("unauthorized"))
		gone, err := b.ClusterGone(cluster)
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
			DiskSize: resource.MustParse("200Gi"),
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
				DiskSize     string                       `json:"diskSize"`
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
	assert.Equal(t, "200Gi", values.Spec.WorkerPool.DiskSize, "the operator sizes instances against the disk budget too")

	_, err = bootstrap.RunnerValues(bootstrap.Runner{Name: "x"})
	assert.Error(t, err)
}
