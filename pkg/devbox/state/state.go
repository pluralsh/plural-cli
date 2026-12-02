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
	// SubstrateVersion is the agent-substrate chart version a new project's global service gets, when the user chose
	// one; empty means the CLI's default.
	SubstrateVersion string `json:"substrateVersion,omitempty"`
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
	// Charts is the chart repository and chart versions up or runner add last used, which later ones reuse.
	Charts *Charts `json:"charts,omitempty"`

	K3s       *K3s       `json:"k3s,omitempty"`
	Project   *Project   `json:"project,omitempty"`
	Cluster   *Cluster   `json:"cluster,omitempty"`
	Substrate *Substrate `json:"substrate,omitempty"`
	Runners   []Runner   `json:"runners,omitempty"`

	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type K3s struct {
	Unit       string `json:"unit"`
	ConfigPath string `json:"configPath"`
	DataDir    string `json:"dataDir"`
	Version    string `json:"version"`
}

type Project struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Created is set when the CLI created the project, so down may delete it once it's empty.
	Created bool `json:"created"`
}

type Cluster struct {
	ID     string `json:"id"`
	Handle string `json:"handle"`
	// Created is set for registrations a devbox setup made (and carry the device tag); down only removes those.
	Created bool `json:"created"`
}

type Substrate struct {
	GlobalServiceID string `json:"globalServiceId"`
	Name            string `json:"name"`
	// Created is set when this device created the project's global service rather than reusing another's.
	Created bool `json:"created"`
}

type Runner struct {
	Name         string `json:"name"`
	ServiceID    string `json:"serviceId"`
	SandboxClass string `json:"sandboxClass"`
	// WorkerCPU and WorkerMemory are the worker's limits, the share of the node this runner's instances use.
	WorkerCPU    string `json:"workerCpu"`
	WorkerMemory string `json:"workerMemory"`
	MaxInstances int32  `json:"maxInstances"`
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
