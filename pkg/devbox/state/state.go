// Package state keeps what `plural devbox` set up on this machine in ~/.plural/devbox.yml, so re-runs resume, `status`
// reports and `down` removes only what the CLI created. It holds no tokens or other secrets.
package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"
	"sigs.k8s.io/yaml"

	"github.com/pluralsh/plural-cli/pkg/config"
)

const (
	fileName = "devbox.yml"
	lockName = "devbox.lock"
	// Version is the schema version of the file; Load refuses newer ones.
	Version = 1
)

// ClusterMode is how the device's cluster came to be.
type ClusterMode string

const (
	// ModeK3s is a k3s server the CLI runs as its own systemd unit (Linux).
	ModeK3s ClusterMode = "k3s"
	// ModeExisting is a cluster the user pointed the CLI at with --existing-cluster.
	ModeExisting ClusterMode = "existing"
)

// Charts is where the device's charts come from.
type Charts struct {
	URL           string `json:"url,omitempty"`
	RunnerVersion string `json:"runnerVersion,omitempty"`
}

type State struct {
	Version int         `json:"version"`
	Mode    ClusterMode `json:"mode"`
	// ConsoleURL is the Console the device is registered with; up refuses a different one.
	ConsoleURL string `json:"consoleUrl"`
	// Kubeconfig is the single-context kubeconfig every subcommand uses, never the ambient one.
	Kubeconfig string `json:"kubeconfig"`
	// KubeSystemUID identifies the cluster: every write first checks the kubeconfig still points at it.
	KubeSystemUID string `json:"kubeSystemUid,omitempty"`
	// Arch and KVM are what the preflight probe found on the node.
	Arch string `json:"arch,omitempty"`
	KVM  bool   `json:"kvm,omitempty"`
	// KVMProbed tells a KVM that's absent from one that wasn't checked (up --skip-checks).
	KVMProbed bool `json:"kvmProbed,omitempty"`
	// AgentInstalled is set once this setup installed the deployment operator, so up tells its own operator from
	// one another Console registration put on the cluster.
	AgentInstalled bool `json:"agentInstalled,omitempty"`
	// SetupPending remains set if up stops during operator installation or the runner wait.
	SetupPending bool `json:"setupPending,omitempty"`
	// Charts is the chart repository and chart versions up or runner add last used, which later ones reuse.
	Charts *Charts `json:"charts,omitempty"`

	K3s       *K3s       `json:"k3s,omitempty"`
	Project   *Project   `json:"project,omitempty"`
	Cluster   *Cluster   `json:"cluster,omitempty"`
	Substrate *Substrate `json:"substrate,omitempty"`
	Runners   []Runner   `json:"runners,omitempty"`
	// PendingRunners are runners down removed from Console whose DevboxRunners may still be on the cluster. down
	// keeps them until Agent Substrate's SandboxConfigs, which their devboxes use, are dealt with.
	PendingRunners []string `json:"pendingRunners,omitempty"`

	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type K3s struct {
	Unit       string `json:"unit"`
	ConfigPath string `json:"configPath"`
	DataDir    string `json:"dataDir"`
	Version    string `json:"version"`
}

// Project is the service catalog's project the device joined.
type Project struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type Cluster struct {
	ID     string `json:"id"`
	Handle string `json:"handle"`
	// Created is set for registrations a devbox setup made (and carry the device tag); down only removes those.
	Created bool `json:"created"`
}

// Substrate is the project's Agent Substrate global service, which the service catalog set up.
type Substrate struct {
	GlobalServiceID string `json:"globalServiceId"`
	Name            string `json:"name"`
}

type Runner struct {
	Name      string `json:"name"`
	ServiceID string `json:"serviceId"`
	// Catalog is set for the default runner the project's catalog global service deploys, from the sizes up writes
	// into the cluster's metadata. It has no service of the CLI's: down removes it by untagging the cluster.
	Catalog bool `json:"catalog,omitempty"`
	// InstanceCPU, InstanceMemory and InstanceDisk are each devbox's sizes, which a re-run of up keeps.
	InstanceCPU    string `json:"instanceCpu,omitempty"`
	InstanceMemory string `json:"instanceMemory,omitempty"`
	InstanceDisk   string `json:"instanceDisk,omitempty"`
	SandboxClass   string `json:"sandboxClass"`
	// WorkerCPU and WorkerMemory are the worker's limits, the share of the node this runner's instances use.
	WorkerCPU    string `json:"workerCpu"`
	WorkerMemory string `json:"workerMemory"`
	MaxInstances int32  `json:"maxInstances"`
	// DiskBudget is the node disk this runner's devboxes may fill (its WorkerPool's diskSize). Other runners on the
	// device are sized around it.
	DiskBudget string `json:"diskBudget,omitempty"`
	// DiskBudgetConfirmedOnWSL marks a budget explicitly supplied or confirmed on a WSL device.
	DiskBudgetConfirmedOnWSL bool `json:"diskBudgetConfirmedOnWsl,omitempty"`
}

// Path is ~/.plural/devbox.yml.
func Path() (string, error) {
	return config.PluralDir(fileName)
}

// Load reads the state file, returning (nil, nil) when there is none.
func Load() (*State, error) {
	path, err := Path()
	if err != nil {
		return nil, err
	}
	return LoadFrom(path)
}

func LoadFrom(path string) (*State, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s := &State{}
	if err := yaml.UnmarshalStrict(data, s); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	if s.Version > Version {
		return nil, fmt.Errorf("%s was written by a newer plural CLI (state version %d), upgrade the CLI", path, s.Version)
	}
	return s, nil
}

// Save writes the state file, readable by its owner only.
func (s *State) Save() error {
	path, err := Path()
	if err != nil {
		return err
	}
	return s.SaveTo(path)
}

func (s *State) SaveTo(path string) error {
	now := time.Now().UTC()
	if s.CreatedAt.IsZero() {
		s.CreatedAt = now
	}
	s.UpdatedAt = now
	s.Version = Version

	data, err := yaml.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// Write and rename, so an interrupted run never leaves a half-written file.
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Unregistered reports whether down has finished removing the Console setup.
// The pinned cluster and CLI-installed operator can still be present.
func (s *State) Unregistered() bool {
	return s.Project == nil && s.Cluster == nil && s.Substrate == nil && len(s.Runners) == 0 && len(s.PendingRunners) == 0 && !s.SetupPending
}

// Runner returns the named runner, or nil.
func (s *State) Runner(name string) *Runner {
	for i := range s.Runners {
		if s.Runners[i].Name == name {
			return &s.Runners[i]
		}
	}
	return nil
}

// SetRunner adds or replaces a runner by name.
func (s *State) SetRunner(r Runner) {
	if existing := s.Runner(r.Name); existing != nil {
		*existing = r
		return
	}
	s.Runners = append(s.Runners, r)
}

// RemoveRunner drops a runner by name.
func (s *State) RemoveRunner(name string) {
	out := s.Runners[:0]
	for _, r := range s.Runners {
		if r.Name != name {
			out = append(out, r)
		}
	}
	s.Runners = out
}

// Lock takes the per-user lock that keeps two devbox commands from running at once. Call the returned func to
// release it.
func Lock() (func(), error) {
	path, err := config.PluralDir(lockName)
	if err != nil {
		return nil, err
	}
	return LockAt(path)
}

func LockAt(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	lock := flock.New(path)
	locked, err := lock.TryLock()
	if err != nil {
		return nil, err
	}
	if !locked {
		return nil, fmt.Errorf("another plural devbox command is running (lock %s)", path)
	}
	return func() { _ = lock.Unlock() }, nil
}
