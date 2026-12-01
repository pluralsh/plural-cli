package bootstrap

import (
	"fmt"

	"sigs.k8s.io/yaml"

	"github.com/pluralsh/plural-cli/pkg/devbox/capacity"
)

const (
	// ChartsRepository is where Plural publishes the agent-substrate and devbox-runner charts.
	ChartsRepository = "oci://ghcr.io/pluralsh/charts"
	SubstrateChart   = "agent-substrate"
	RunnerChart      = "devbox-runner"
	// DefaultSubstrateVersion and DefaultRunnerVersion are the chart versions a new setup uses.
	DefaultSubstrateVersion = "0.1.2"
	DefaultRunnerVersion    = "0.1.0"

	// SubstrateNamespace is the only namespace agent-substrate installs into.
	SubstrateNamespace = "ate-system"
	// SubstrateService is the name of the service the substrate global service creates on each cluster, which
	// runner services depend on.
	SubstrateService = "agent-substrate"
	// RunnerNamespace holds the runner releases; DevboxRunners themselves are cluster-scoped.
	RunnerNamespace = "plrl-devbox"

	// DeviceTag marks the clusters `plural devbox up` set up; the substrate global service targets it.
	DeviceTagName  = "plural.sh/devbox"
	DeviceTagValue = "byod"
)

// SubstrateValues are agent-substrate's values for single-node devices. One project global service serves every
// device in the project, so nothing here may depend on a device: both architectures' microVM assets are staged, both
// sandbox configs are on (each runner picks its own), sizes are fixed, and the CloudNativePG operator is always
// bundled (preflight warns about a cluster that already runs one).
func SubstrateValues() (string, error) {
	values := map[string]any{
		// Wires Substrate to the deployment operator's devbox-gateway.
		"devboxes":  map[string]any{"enabled": true},
		"otel":      map[string]any{"endpoint": ""},
		"apiServer": map[string]any{"replicas": 1},
		"idpServer": map[string]any{"replicas": 1},
		// RustFS on the node's disk: k3s's local-path provisioner doesn't enforce the size.
		"rustfs":      map[string]any{"enabled": true, "persistence": map[string]any{"size": "50Gi"}},
		"objectStore": map[string]any{"backend": "s3"},
		"postgres": map[string]any{
			"mode": "cnpg",
			"cnpg": map[string]any{"instances": 1, "storage": map[string]any{"size": "2Gi"}},
		},
		"cloudnative-pg": map[string]any{"enabled": true},
		"sandboxConfigs": map[string]any{
			"gvisor":  map[string]any{"enabled": true},
			"microvm": map[string]any{"enabled": true},
		},
		// Stages the microVM binaries into RustFS, where atelet fetches them; idempotent, skips what's there.
		"assetStaging": map[string]any{"enabled": true, "arches": []string{"amd64", "arm64"}},
		// Byte budgets for atelet's file caches; the defaults (50Gi, 10Gi) assume a dedicated cloud disk.
		"atelet": map[string]any{
			"snapshotCacheMaxBytes":     int64(10 << 30),
			"sandboxAssetCacheMaxBytes": int64(2 << 30),
		},
	}
	out, err := yaml.Marshal(values)
	return string(out), err
}

// Runner is what `up` and `runner add` ask for.
type Runner struct {
	Name    string
	Sandbox string
	// Agents are the coding agents; the first is the default.
	Agents         []string
	Image          string
	SCMConnections []string
	Plan           capacity.Plan
}

// RunnerValues are the devbox-runner chart's values for one runner.
func RunnerValues(r Runner) (string, error) {
	if len(r.Agents) == 0 {
		return "", fmt.Errorf("runner %s needs at least one agent", r.Name)
	}
	agents := make([]map[string]any, 0, len(r.Agents))
	for i, a := range r.Agents {
		agent := map[string]any{"type": a}
		if i == 0 {
			agent["default"] = true
		}
		agents = append(agents, agent)
	}

	spec := map[string]any{
		"agents": agents,
		"resources": map[string]any{
			"cpu":    r.Plan.InstanceCPU.String(),
			"memory": r.Plan.InstanceMemory.String(),
			"disk":   r.Plan.InstanceDisk.String(),
		},
		"home": map[string]any{"storage": "Snapshot"},
		"workerPool": map[string]any{
			"sandboxClass": r.Sandbox,
			"replicas":     1,
			"maxInstances": r.Plan.MaxInstances,
			"resources": map[string]any{
				"requests": map[string]any{"cpu": r.Plan.WorkerCPU.String(), "memory": r.Plan.WorkerMemory.String()},
				"limits":   map[string]any{"cpu": r.Plan.WorkerCPU.String(), "memory": r.Plan.WorkerMemory.String()},
			},
		},
	}
	if r.Image != "" {
		spec["image"] = r.Image
	}
	if len(r.SCMConnections) > 0 {
		spec["scmConnections"] = r.SCMConnections
	}

	out, err := yaml.Marshal(map[string]any{
		"name":   r.Name,
		"labels": map[string]any{DeviceTagName: DeviceTagValue},
		"spec":   spec,
	})
	return string(out), err
}
