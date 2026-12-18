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
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"

	"github.com/pluralsh/plural-cli/pkg/console"
	consoleerrors "github.com/pluralsh/plural-cli/pkg/console/errors"
	"github.com/pluralsh/plural-cli/pkg/devbox/capacity"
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

// ErrNotDeviceProject is returned for a project the devbox-device catalog entry didn't set up.
var ErrNotDeviceProject = errors.New("not a devbox device project")

// CatalogHint says how to set a project up for devices.
const CatalogHint = "set one up with the devbox-device entry of Console's devbox service catalog, merge its PR, " +
	"then pass its name with --project"

// DeviceProject checks that project name was set up by the devbox-device catalog entry, through GitOps: it allows
// agent workloads and has the entry's Agent Substrate and runner global services. It returns the project and its
// Substrate. Neither was created by this CLI, so down never deletes them.
func (b *Bootstrapper) DeviceProject(name string) (*state.Project, *state.Substrate, error) {
	project, err := b.Console.GetProject(name)
	if consoleerrors.NotFound(err) || (err == nil && project == nil) {
		return nil, nil, fmt.Errorf("%w: project %s doesn't exist; %s", ErrNotDeviceProject, name, CatalogHint)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("looking up project %s: %w", name, err)
	}
	return b.deviceProject(project)
}

func (b *Bootstrapper) deviceProject(project *consoleclient.ProjectFragment) (*state.Project, *state.Substrate, error) {
	name := project.Name
	if project.AllowAgents == nil || !*project.AllowAgents {
		return nil, nil, fmt.Errorf("%w: project %s doesn't allow agent workloads, which devbox runners are; %s",
			ErrNotDeviceProject, name, CatalogHint)
	}
	substrate, err := b.projectGlobalService(project, naming.SubstrateGlobalService(name))
	if err != nil {
		return nil, nil, err
	}
	if _, err := b.projectGlobalService(project, naming.RunnerGlobalService(name)); err != nil {
		return nil, nil, err
	}
	return &state.Project{ID: project.ID, Name: project.Name},
		&state.Substrate{GlobalServiceID: substrate.ID, Name: substrate.Name}, nil
}

func (b *Bootstrapper) projectGlobalService(project *consoleclient.ProjectFragment, name string) (*consoleclient.GlobalServiceFragment, error) {
	global, err := b.Console.GetGlobalServiceByName(name)
	if err != nil {
		return nil, fmt.Errorf("looking up global service %s: %w", name, err)
	}
	if global == nil {
		return nil, fmt.Errorf("%w: project %s has no global service %s; %s", ErrNotDeviceProject, project.Name, name, CatalogHint)
	}
	if global.Project == nil || global.Project.ID != project.ID {
		return nil, fmt.Errorf("%w: global service %s belongs to another project", ErrNotDeviceProject, name)
	}
	return global, nil
}

// DeviceProjects lists the projects the devbox-device catalog entry set up, for up to offer when no --project is given.
func (b *Bootstrapper) DeviceProjects() ([]string, error) {
	projects, err := b.Console.ListProjects()
	if err != nil {
		return nil, fmt.Errorf("listing projects: %w", err)
	}
	var names []string
	for _, p := range projects {
		if p == nil || p.AllowAgents == nil || !*p.AllowAgents {
			continue
		}
		if _, _, err := b.deviceProject(p); err != nil {
			if errors.Is(err, ErrNotDeviceProject) {
				continue
			}
			return nil, err
		}
		names = append(names, p.Name)
	}
	return names, nil
}

// ClusterUIDMetadata is the Console cluster metadata key holding the kube-system UID of the cluster a devbox setup
// registered, so a registration is only ever reused by that same cluster.
const ClusterUIDMetadata = "plural.sh/devbox-cluster-uid"

const (
	// DeviceMetadata is the Console cluster metadata key holding what the catalog's templates need of the device:
	// DeviceMetadata.runner is its default runner's DeviceRunner.
	DeviceMetadata = "devbox"
	// DefaultRunnerName is the runner the catalog's runner global service deploys to each device.
	DefaultRunnerName = "default"
	// RunnerTagName selects the clusters the catalog's runner global service deploys to. down removes it first, so
	// Console drains the runner while Agent Substrate still runs.
	RunnerTagName  = "plural.sh/devbox-runner"
	RunnerTagValue = "default"
)

// DeviceRunner is the default runner's sizes, in the cluster metadata the catalog's runner-device.yaml.liquid reads.
type DeviceRunner struct {
	SandboxClass string `json:"sandboxClass"`
	// CPU, Memory and Disk are each devbox's.
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
	Disk   string `json:"disk"`
	// WorkerCPU and WorkerMemory are the worker's limits.
	WorkerCPU    string `json:"workerCPU"`
	WorkerMemory string `json:"workerMemory"`
	MaxInstances int32  `json:"maxInstances"`
	// DiskSize is the worker's disk budget, empty without one.
	DiskSize string `json:"diskSize,omitempty"`
}

// DeviceRunnerOf is the cluster metadata for runner r.
func DeviceRunnerOf(r Runner) DeviceRunner {
	d := DeviceRunner{
		SandboxClass: r.Sandbox,
		CPU:          r.Plan.InstanceCPU.String(),
		Memory:       r.Plan.InstanceMemory.String(),
		Disk:         r.Plan.InstanceDisk.String(),
		WorkerCPU:    r.Plan.WorkerCPU.String(),
		WorkerMemory: r.Plan.WorkerMemory.String(),
		MaxInstances: r.Plan.MaxInstances,
	}
	if !r.Plan.DiskSize.IsZero() {
		d.DiskSize = r.Plan.DiskSize.String()
	}
	return d
}

// deviceMetadata is existing with the cluster UID and the default runner set, keeping every other key: Console
// replaces a cluster's metadata whole.
func deviceMetadata(existing map[string]any, clusterUID string, runner DeviceRunner) (string, error) {
	metadata := make(map[string]any, len(existing)+2)
	for k, v := range existing {
		metadata[k] = v
	}
	device := map[string]any{}
	if old, ok := existing[DeviceMetadata].(map[string]any); ok {
		for k, v := range old {
			device[k] = v
		}
	}
	device["runner"] = runner
	metadata[DeviceMetadata] = device
	metadata[ClusterUIDMetadata] = clusterUID
	out, err := json.Marshal(metadata)
	return string(out), err
}

// recordedSandbox is the default runner's sandbox class in a cluster's metadata, empty when there's none.
func recordedSandbox(metadata map[string]any) string {
	device, _ := metadata[DeviceMetadata].(map[string]any)
	runner, _ := device["runner"].(map[string]any)
	sandbox, _ := runner["sandboxClass"].(string)
	return sandbox
}

// deviceTags are tags with the device and runner tags added. Console replaces a cluster's tags whole.
func deviceTags(tags []*consoleclient.ClusterTags) []*consoleclient.TagAttributes {
	out := []*consoleclient.TagAttributes{{Name: DeviceTagName, Value: DeviceTagValue}, {Name: RunnerTagName, Value: RunnerTagValue}}
	for _, t := range tags {
		if t != nil && t.Name != DeviceTagName && t.Name != RunnerTagName {
			out = append(out, &consoleclient.TagAttributes{Name: t.Name, Value: t.Value})
		}
	}
	return out
}

// EnsureCluster registers the device cluster (kube-system UID clusterUID) in the project, or reuses the registration
// a devbox setup made for this same cluster. Either way the cluster carries the default runner's sizes in its
// metadata and the tags the catalog's global services select, which a new registration gets from the start, so
// Console's first render of the runner already has the right sandbox class: it can't change afterwards. It returns
// the deploy token, and whether the agent must be (re)installed: for a new registration, or one whose agent never
// connected.
func (b *Bootstrapper) EnsureCluster(handle, clusterUID string, project *state.Project, runner DeviceRunner) (*state.Cluster, string, bool, error) {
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
		case existing.Metadata[ClusterUIDMetadata] != clusterUID:
			// Another device's registration: sharing it would share its deploy token, and down here would delete it.
			return nil, "", false, fmt.Errorf("cluster %s belongs to another device; pick another name with --name", handle)
		}
		if recorded := recordedSandbox(existing.Metadata); recorded != "" && recorded != runner.SandboxClass {
			return nil, "", false, fmt.Errorf("the default runner of cluster %s runs %s devboxes, which can't change to %s; pass --sandbox %s",
				handle, recorded, runner.SandboxClass, recorded)
		}
		metadata, err := deviceMetadata(existing.Metadata, clusterUID, runner)
		if err != nil {
			return nil, "", false, err
		}
		if _, err := b.Console.UpdateCluster(existing.ID, consoleclient.ClusterUpdateAttributes{
			Metadata: &metadata,
			Tags:     deviceTags(existing.Tags),
		}); err != nil {
			return nil, "", false, fmt.Errorf("updating cluster %s's runner sizes: %w", handle, err)
		}
		token, err := b.Console.GetDeployToken(&existing.ID, nil)
		if err != nil {
			return nil, "", false, fmt.Errorf("reading cluster %s's deploy token: %w", handle, err)
		}
		b.logf("Using cluster %s", handle)
		return &state.Cluster{ID: existing.ID, Handle: handle, Created: true}, token, existing.PingedAt == nil, nil
	}

	metadata, err := deviceMetadata(nil, clusterUID, runner)
	if err != nil {
		return nil, "", false, err
	}
	created, err := b.Console.CreateCluster(consoleclient.ClusterAttributes{
		Name:      handle,
		Handle:    &handle,
		ProjectID: &project.ID,
		Tags:      deviceTags(nil),
		Metadata:  &metadata,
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

// DetachRunner removes the runner tag from the cluster, so Console drains the default runner the catalog's global
// service deployed, and reports whether the cluster had it. The cluster keeps its other tags, and the device tag,
// which also keeps the tag list from going empty: Console would read an empty one as no change.
func (b *Bootstrapper) DetachRunner(cluster *state.Cluster) (bool, error) {
	existing, err := b.Console.GetCluster(&cluster.ID, nil)
	if consoleerrors.NotFound(err) || (err == nil && existing == nil) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("looking up cluster %s: %w", cluster.Handle, err)
	}
	tags := []*consoleclient.TagAttributes{{Name: DeviceTagName, Value: DeviceTagValue}}
	tagged := false
	for _, t := range existing.Tags {
		switch {
		case t == nil || t.Name == DeviceTagName:
		case t.Name == RunnerTagName:
			tagged = true
		default:
			tags = append(tags, &consoleclient.TagAttributes{Name: t.Name, Value: t.Value})
		}
	}
	if !tagged {
		return false, nil
	}
	if _, err := b.Console.UpdateCluster(existing.ID, consoleclient.ClusterUpdateAttributes{Tags: tags}); err != nil {
		return false, fmt.Errorf("removing the default runner from cluster %s: %w", cluster.Handle, err)
	}
	b.logf("Removing the default runner from cluster %s", cluster.Handle)
	return true, nil
}

// EnsureRunner creates the runner's service on the device cluster, or keeps an existing one as is (later edits
// happen in Console).
func (b *Bootstrapper) EnsureRunner(ctx context.Context, device dynamic.Interface, cluster *state.Cluster, r Runner, version string, wsl bool) (*state.Runner, error) {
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
	if !r.Plan.DiskSize.IsZero() {
		record.DiskBudget = r.Plan.DiskSize.String()
	}
	if err == nil && existing != nil {
		// Only a run that stopped before saving the state gets here; the service keeps the values it was created with.
		if wsl {
			if err := verifyExistingWSLRunner(ctx, device, cluster, existing, r); err != nil {
				return nil, err
			}
			record.DiskBudgetConfirmedOnWSL = true
			b.logf("Runner %s already exists; recording its verified sizes", r.Name)
		} else {
			b.logf("Runner %s already exists; recording this run's sizes for it", r.Name)
		}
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
	b.logf("Created runner %s (%s, %s at once)", r.Name, r.Sandbox, Devboxes(r.Plan.MaxInstances))
	record.ServiceID = created.ID
	record.DiskBudgetConfirmedOnWSL = wsl
	return record, nil
}

// verifyExistingWSLRunner only adopts an applied runner owned by the service with the sizes the user approved.
func verifyExistingWSLRunner(ctx context.Context, device dynamic.Interface, cluster *state.Cluster, service *consoleclient.ServiceDeploymentExtended, r Runner) error {
	if cluster.ID == "" || service.ID == "" || service.Cluster == nil || service.Cluster.ID != cluster.ID || service.DeletedAt != nil {
		return fmt.Errorf("cannot recover runner %s: the Console service is missing its device identity or is being deleted", r.Name)
	}
	if service.DryRun != nil && *service.DryRun {
		return fmt.Errorf("cannot recover runner %s while its Console service is in dry-run mode", r.Name)
	}
	// Console marks pending edits STALE even if a component still reports its previous sync.
	if service.Status != consoleclient.ServiceDeploymentStatusHealthy && service.Status != consoleclient.ServiceDeploymentStatusSynced {
		return fmt.Errorf("runner %s's Console service is %s; check its sync status in Console before retrying runner add", r.Name, service.Status)
	}
	if device == nil {
		return fmt.Errorf("cannot recover runner %s without a device Kubernetes client", r.Name)
	}
	obj, err := device.Resource(DevboxRunners).Get(ctx, r.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return fmt.Errorf("runner %s already exists in Console but its DevboxRunner has not been applied yet; wait for the service to sync, then retry runner add", r.Name)
	}
	if err != nil {
		return fmt.Errorf("reading the existing DevboxRunner %s: %w", r.Name, err)
	}
	if obj.GetDeletionTimestamp() != nil || obj.GetAnnotations()[OwningInventoryAnnotation] != service.ID {
		return fmt.Errorf("cannot recover runner %s: its DevboxRunner is being deleted or is not owned by the Console service", r.Name)
	}
	if !hasSyncedRunnerComponent(service, obj) {
		return fmt.Errorf("cannot recover runner %s until Console reports its applied DevboxRunner is synced", r.Name)
	}
	return verifyAppliedRunnerSizing(obj, r)
}

func verifyAppliedRunnerSizing(obj *unstructured.Unstructured, r Runner) error {
	var live struct {
		Home struct {
			Storage string `json:"storage"`
		} `json:"home"`
		Resources struct {
			CPU    resource.Quantity `json:"cpu"`
			Memory resource.Quantity `json:"memory"`
			Disk   resource.Quantity `json:"disk"`
		} `json:"resources"`
		WorkerPool struct {
			DiskSize                      resource.Quantity           `json:"diskSize"`
			Replicas                      int32                       `json:"replicas"`
			MaxInstances                  int32                       `json:"maxInstances"`
			SandboxClass                  string                      `json:"sandboxClass"`
			Resources                     corev1.ResourceRequirements `json:"resources"`
			Autoscaling                   *struct{}                   `json:"autoscaling"`
			AdditionalPools               []struct{}                  `json:"additionalPools"`
			Zones                         []string                    `json:"zones"`
			DiskReservePercent            *int32                      `json:"diskReservePercent"`
			SuspendedSnapshotsPerInstance *int32                      `json:"suspendedSnapshotsPerInstance"`
		} `json:"workerPool"`
	}
	spec, found, err := unstructured.NestedMap(obj.Object, "spec")
	if err != nil || !found {
		return fmt.Errorf("cannot read the applied spec for runner %s", r.Name)
	}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(spec, &live); err != nil {
		return fmt.Errorf("reading the applied sizes for runner %s: %w", r.Name, err)
	}

	pool, plan := live.WorkerPool, r.Plan
	if pool.DiskSize.Sign() <= 0 {
		return fmt.Errorf("cannot recover runner %s without a positive disk budget; set its disk budget in Console first", r.Name)
	}
	if pool.DiskSize.Cmp(plan.DiskSize) != 0 {
		return fmt.Errorf("runner %s has an applied disk budget of %s and an approved budget of %s; if the applied limit fits on the Windows drive, retry with --disk-budget %s",
			r.Name, pool.DiskSize.String(), plan.DiskSize.String(), pool.DiskSize.String())
	}
	if live.Home.Storage != runnerHomeStorage ||
		(pool.DiskReservePercent != nil && *pool.DiskReservePercent != capacity.DiskReservePercent) ||
		(pool.SuspendedSnapshotsPerInstance != nil && *pool.SuspendedSnapshotsPerInstance != capacity.SuspendedSnapshotsPerInstance) {
		return fmt.Errorf("runner %s already exists with different storage settings; review its home storage and snapshot capacity in Console before retrying runner add", r.Name)
	}
	if pool.Replicas != 1 || pool.Autoscaling != nil || len(pool.AdditionalPools) != 0 || len(pool.Zones) != 0 ||
		pool.MaxInstances != plan.MaxInstances || pool.SandboxClass != r.Sandbox ||
		pool.Resources.Requests.Cpu().Cmp(plan.WorkerCPU) != 0 || pool.Resources.Limits.Cpu().Cmp(plan.WorkerCPU) != 0 ||
		pool.Resources.Requests.Memory().Cmp(plan.WorkerMemory) != 0 || pool.Resources.Limits.Memory().Cmp(plan.WorkerMemory) != 0 ||
		live.Resources.CPU.Cmp(plan.InstanceCPU) != 0 || live.Resources.Memory.Cmp(plan.InstanceMemory) != 0 ||
		live.Resources.Disk.Cmp(plan.InstanceDisk) != 0 {
		return fmt.Errorf("runner %s already exists with different sizing (sandbox %s, max instances %d, instance CPU %s, memory %s, disk %s); review its sizing in Console before retrying runner add",
			r.Name, pool.SandboxClass, pool.MaxInstances, live.Resources.CPU.String(), live.Resources.Memory.String(), live.Resources.Disk.String())
	}
	return nil
}

func hasSyncedRunnerComponent(service *consoleclient.ServiceDeploymentExtended, obj *unstructured.Unstructured) bool {
	if obj.GetUID() == "" {
		return false
	}
	for _, component := range service.Components {
		if component.GetKind() == obj.GetKind() && component.GetName() == obj.GetName() &&
			component.GetGroup() != nil && *component.GetGroup() == DevboxRunners.Group &&
			component.GetUID() != nil && *component.GetUID() == string(obj.GetUID()) {
			return component.GetSynced()
		}
	}
	return false
}

// Devboxes is "up to n devboxes", or "1 devbox".
func Devboxes(n int32) string {
	if n == 1 {
		return "1 devbox"
	}
	return fmt.Sprintf("up to %d devboxes", n)
}
