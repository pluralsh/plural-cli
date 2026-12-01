// Package bootstrap registers a device with Console and sets up its devbox services. Every step looks before it
// creates, so a re-run picks up where an interrupted one stopped, and `down` removes only what a step recorded as
// created by this CLI.
package bootstrap

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	consoleclient "github.com/pluralsh/console/go/client"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/pluralsh/plural-cli/pkg/console"
	consoleerrors "github.com/pluralsh/plural-cli/pkg/console/errors"
	"github.com/pluralsh/plural-cli/pkg/devbox/naming"
	"github.com/pluralsh/plural-cli/pkg/devbox/state"
)

// Agent installs the deployment operator on the device cluster (client.Plural.DoInstallOperator in the CLI).
type Agent interface {
	Installed() (bool, error)
	Install(url, token, clusterID string) error
}

type Bootstrapper struct {
	Console console.ConsoleClient
	Kube    kubernetes.Interface
	Agent   Agent
	Out     io.Writer
	// ChartsURL is the Helm repository (oci:// or https://) with agent-substrate and devbox-runner; empty uses
	// ChartsRepository.
	ChartsURL string
}

func (b *Bootstrapper) chartsURL() *string {
	if b.ChartsURL != "" {
		return new(b.ChartsURL)
	}
	return new(ChartsRepository)
}

func (b *Bootstrapper) logf(format string, args ...any) {
	if b.Out != nil {
		_, _ = fmt.Fprintf(b.Out, format+"\n", args...)
	}
}

// ErrAgentsNotAllowed is returned when the project can't run devboxes and the user can't change that.
var ErrAgentsNotAllowed = errors.New("project doesn't allow agent workloads")

// EnsureProject finds the project or creates it with agent workloads allowed. Only Console admins can allow agents,
// so an existing project without them stops here with what to ask an admin for.
func (b *Bootstrapper) EnsureProject(name string) (*state.Project, error) {
	project, err := b.Console.GetProject(name)
	if err != nil && !consoleerrors.NotFound(err) {
		return nil, fmt.Errorf("looking up project %s: %w", name, err)
	}
	if err == nil && project != nil {
		if project.AllowAgents == nil || !*project.AllowAgents {
			return nil, fmt.Errorf("%w: project %s exists but doesn't allow agent workloads, which devbox runners are. "+
				"A Console admin can enable \"allow agents\" on it, or pick another project with --project", ErrAgentsNotAllowed, name)
		}
		b.logf("Using project %s", name)
		return &state.Project{ID: project.ID, Name: project.Name}, nil
	}

	created, err := b.Console.CreateProject(consoleclient.ProjectAttributes{
		Name:        name,
		Description: new("Devbox device set up by plural devbox up"),
		AllowAgents: new(true),
	})
	if err != nil {
		if consoleerrors.Like(err, "admin") || consoleerrors.Like(err, "forbidden") || consoleerrors.Like(err, "permission") {
			return nil, fmt.Errorf("%w: creating project %s with agent workloads allowed needs a Console admin. "+
				"Ask an admin to create it (with \"allow agents\" on), then re-run with --project %s: %v", ErrAgentsNotAllowed, name, name, err)
		}
		return nil, fmt.Errorf("creating project %s: %w", name, err)
	}
	b.logf("Created project %s", name)
	return &state.Project{ID: created.ID, Name: created.Name, Created: true}, nil
}

// ClusterUIDMetadata is the Console cluster metadata key holding the kube-system UID of the cluster a devbox setup
// registered, so a registration is only ever reused by that same cluster.
const ClusterUIDMetadata = "plural.sh/devbox-cluster-uid"

// EnsureCluster registers the device cluster (kube-system UID clusterUID) in the project, or reuses the registration
// a devbox setup made for this same cluster. recordedID is the registration this machine's state already holds, if
// any: one made before the UID was recorded is trusted and gets it. It returns the deploy token, and whether the
// agent must be (re)installed: for a new registration, or one whose agent never connected.
func (b *Bootstrapper) EnsureCluster(handle, clusterUID, recordedID string, project *state.Project) (*state.Cluster, string, bool, error) {
	existing, err := b.Console.GetCluster(nil, &handle)
	if err != nil && !consoleerrors.NotFound(err) {
		return nil, "", false, fmt.Errorf("looking up cluster %s: %w", handle, err)
	}
	if err == nil && existing != nil {
		switch {
		case existing.Project == nil || existing.Project.ID != project.ID:
			return nil, "", false, fmt.Errorf("cluster %s is already registered in another project; remove it (plural devbox down) or pick its project with --project", handle)
		case existing.DeletedAt != nil:
			return nil, "", false, fmt.Errorf("cluster %s is still being deleted in Console; wait until it's gone, then re-run", handle)
		case !hasDeviceTag(existing.Tags):
			// Only a registration a devbox setup made: adopting any other would hand its services, and its
			// deletion on down, to this device.
			return nil, "", false, fmt.Errorf("cluster %s exists in Console but wasn't set up by plural devbox; pick another name with --name", handle)
		case existing.Metadata[ClusterUIDMetadata] == nil && recordedID != "" && existing.ID == recordedID:
			// This machine's own registration from before the UID was recorded.
			if err := b.recordClusterUID(existing, clusterUID); err != nil {
				return nil, "", false, err
			}
		case existing.Metadata[ClusterUIDMetadata] != clusterUID:
			// Another device's registration: sharing it would share its deploy token, and down here would delete it.
			return nil, "", false, fmt.Errorf("cluster %s belongs to another device; pick another name with --name", handle)
		}
		token, err := b.Console.GetDeployToken(&existing.ID, nil)
		if err != nil {
			return nil, "", false, fmt.Errorf("reading cluster %s's deploy token: %w", handle, err)
		}
		b.logf("Using cluster %s", handle)
		return &state.Cluster{ID: existing.ID, Handle: handle, Created: true}, token, existing.PingedAt == nil, nil
	}

	metadata, err := json.Marshal(map[string]string{ClusterUIDMetadata: clusterUID})
	if err != nil {
		return nil, "", false, err
	}
	created, err := b.Console.CreateCluster(consoleclient.ClusterAttributes{
		Name:      handle,
		Handle:    &handle,
		ProjectID: &project.ID,
		Tags:      []*consoleclient.TagAttributes{{Name: DeviceTagName, Value: DeviceTagValue}},
		Metadata:  new(string(metadata)),
	})
	if err != nil {
		return nil, "", false, fmt.Errorf("registering cluster %s: %w", handle, err)
	}
	if created.CreateCluster == nil || created.CreateCluster.DeployToken == nil {
		return nil, "", false, fmt.Errorf("no deploy token for cluster %s in Console's response", handle)
	}
	b.logf("Registered cluster %s", handle)
	return &state.Cluster{ID: created.CreateCluster.ID, Handle: handle, Created: true}, *created.CreateCluster.DeployToken, true, nil
}

func (b *Bootstrapper) recordClusterUID(cluster *consoleclient.ClusterFragment, clusterUID string) error {
	metadata := map[string]any{}
	for k, v := range cluster.Metadata {
		metadata[k] = v
	}
	metadata[ClusterUIDMetadata] = clusterUID
	data, err := json.Marshal(metadata)
	if err != nil {
		return err
	}
	if _, err := b.Console.UpdateCluster(cluster.ID, consoleclient.ClusterUpdateAttributes{Metadata: new(string(data))}); err != nil {
		return fmt.Errorf("recording cluster %s's device: %w", cluster.Name, err)
	}
	return nil
}

func hasDeviceTag(tags []*consoleclient.ClusterTags) bool {
	for _, t := range tags {
		if t != nil && t.Name == DeviceTagName && t.Value == DeviceTagValue {
			return true
		}
	}
	return false
}

// EnsureAgent installs the deployment operator. An operator already running is kept unless reinstall is set: a new
// registration's agent must carry its deploy token, and one left from an earlier registration still has the old one.
// Console upgrades the agent after that.
func (b *Bootstrapper) EnsureAgent(cluster *state.Cluster, token string, reinstall bool) error {
	installed, err := b.Agent.Installed()
	if err != nil {
		return fmt.Errorf("checking for the deployment operator: %w", err)
	}
	if installed && !reinstall {
		b.logf("The deployment operator is already installed")
		return nil
	}
	url := b.Console.ExtUrl()
	if agentURL, err := b.Console.AgentUrl(cluster.ID); err == nil {
		url = agentURL
	}
	return b.Agent.Install(url, token, cluster.ID)
}

// EnsureSubstrate creates the project's agent-substrate global service, or reuses it as is: other devices in the
// project share it, so its values are never overwritten here.
func (b *Bootstrapper) EnsureSubstrate(project *state.Project, version string) (*state.Substrate, error) {
	name := naming.SubstrateGlobalService(project.Name)
	existing, err := b.Console.GetGlobalServiceByName(name)
	if err != nil {
		return nil, fmt.Errorf("looking up global service %s: %w", name, err)
	}
	if existing != nil {
		if existing.Project == nil || existing.Project.ID != project.ID {
			return nil, fmt.Errorf("global service %s belongs to another project", name)
		}
		b.logf("Using the project's Agent Substrate (%s)", name)
		return &state.Substrate{GlobalServiceID: existing.ID, Name: name}, nil
	}

	values, err := SubstrateValues()
	if err != nil {
		return nil, err
	}
	created, err := b.Console.CreateGlobalService(consoleclient.GlobalServiceAttributes{
		Name:      name,
		ProjectID: &project.ID,
		Tags:      []*consoleclient.TagAttributes{{Name: DeviceTagName, Value: DeviceTagValue}},
		// Deleting the global service (down on the project's last device) removes Substrate from its clusters.
		Cascade: &consoleclient.CascadeAttributes{Delete: new(true)},
		Template: &consoleclient.ServiceTemplateAttributes{
			Name:       new(SubstrateService),
			Namespace:  new(SubstrateNamespace),
			SyncConfig: &consoleclient.SyncConfigAttributes{CreateNamespace: new(true)},
			Helm: &consoleclient.HelmConfigAttributes{
				URL:     b.chartsURL(),
				Chart:   new(SubstrateChart),
				Version: &version,
				Values:  &values,
			},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("creating global service %s: %w", name, err)
	}
	b.logf("Created the project's Agent Substrate (%s)", name)
	return &state.Substrate{GlobalServiceID: created.ID, Name: name, Created: true}, nil
}

// EnsureRunner creates the runner's service on the device cluster, or keeps an existing one as is (later edits
// happen in Console).
func (b *Bootstrapper) EnsureRunner(cluster *state.Cluster, r Runner, version string, previous *state.Runner) (*state.Runner, error) {
	name := naming.RunnerService(r.Name)
	existing, err := b.Console.GetClusterService(nil, &name, &cluster.Handle)
	if err != nil && !consoleerrors.NotFound(err) {
		return nil, fmt.Errorf("looking up service %s: %w", name, err)
	}
	record := &state.Runner{
		Name:         r.Name,
		SandboxClass: r.Sandbox,
		WorkerCPU:    r.Plan.WorkerCPU.String(),
		WorkerMemory: r.Plan.WorkerMemory.String(),
		MaxInstances: r.Plan.MaxInstances,
	}
	if err == nil && existing != nil {
		b.logf("Runner %s already exists", r.Name)
		// The service keeps its values (later edits happen in Console), so record the sizes it was created with,
		// not this run's plan: other runners are sized against them.
		if previous != nil {
			kept := *previous
			kept.ServiceID = existing.ID
			return &kept, nil
		}
		b.logf("Runner %s's recorded size is this run's plan; if the service was created with other sizes, the next runner's sizing may be off", r.Name)
		record.ServiceID = existing.ID
		return record, nil
	}

	values, err := RunnerValues(r)
	if err != nil {
		return nil, err
	}
	created, err := b.Console.CreateClusterService(&cluster.ID, nil, consoleclient.ServiceDeploymentAttributes{
		Name:         name,
		Namespace:    RunnerNamespace,
		SyncConfig:   &consoleclient.SyncConfigAttributes{CreateNamespace: new(true)},
		Dependencies: []*consoleclient.ServiceDependencyAttributes{{Name: SubstrateService}},
		Helm: &consoleclient.HelmConfigAttributes{
			URL:     b.chartsURL(),
			Chart:   new(RunnerChart),
			Version: &version,
			Values:  &values,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("creating runner service %s: %w", name, err)
	}
	b.logf("Created runner %s (%s, up to %d devboxes at once)", r.Name, r.Sandbox, r.Plan.MaxInstances)
	record.ServiceID = created.ID
	return record, nil
}

// Marker is kube-system/plural-devbox, which records on the cluster itself which Console and project it's set up
// for, so another user's or machine's `up` against the same cluster sees it.
const markerName = "plural-devbox"

type Marker struct {
	ConsoleURL string
	Project    string
	Cluster    string
}

func (b *Bootstrapper) ReadMarker(ctx context.Context) (*Marker, error) {
	cm, err := b.Kube.CoreV1().ConfigMaps(metav1.NamespaceSystem).Get(ctx, markerName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &Marker{ConsoleURL: cm.Data["consoleUrl"], Project: cm.Data["project"], Cluster: cm.Data["cluster"]}, nil
}

func (b *Bootstrapper) WriteMarker(ctx context.Context, m Marker) error {
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: markerName, Namespace: metav1.NamespaceSystem, Labels: map[string]string{"app.kubernetes.io/managed-by": "plural-cli"}},
		Data:       map[string]string{"consoleUrl": m.ConsoleURL, "project": m.Project, "cluster": m.Cluster},
	}
	configMaps := b.Kube.CoreV1().ConfigMaps(metav1.NamespaceSystem)
	if _, err := configMaps.Create(ctx, cm, metav1.CreateOptions{}); apierrors.IsAlreadyExists(err) {
		_, err = configMaps.Update(ctx, cm, metav1.UpdateOptions{})
		return err
	} else {
		return err
	}
}

func (b *Bootstrapper) DeleteMarker(ctx context.Context) error {
	err := b.Kube.CoreV1().ConfigMaps(metav1.NamespaceSystem).Delete(ctx, markerName, metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// CheckMarker refuses to set up a cluster already set up for a different Console, project or device name: another
// registration would replace the agent, and with it the first setup's deploy token.
func CheckMarker(m *Marker, consoleURL, project, handle string) error {
	if m == nil {
		return nil
	}
	if m.ConsoleURL == consoleURL && m.Project == project && m.Cluster == handle {
		return nil
	}
	if m.ConsoleURL == consoleURL && m.Project == project {
		// Most likely this machine's own setup under another name, e.g. the state was lost and the hostname changed.
		return fmt.Errorf("this cluster is already set up as devbox device %s in project %s; if that's this machine's setup, "+
			"re-run with --name %s, otherwise run plural devbox down where it was set up", m.Cluster, m.Project, m.Cluster)
	}
	return fmt.Errorf("this cluster is already set up as devbox device %s in project %s on %s; run plural devbox down there first",
		m.Cluster, m.Project, m.ConsoleURL)
}
