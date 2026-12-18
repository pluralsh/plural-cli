package bootstrap

import (
	"fmt"

	"sigs.k8s.io/yaml"

	"github.com/pluralsh/plural-cli/pkg/devbox/capacity"
)

const (
	// ChartsRepository is where Plural publishes the agent-substrate and devbox-runner charts.
	ChartsRepository = "oci://ghcr.io/pluralsh/charts"
	RunnerChart      = "devbox-runner"
	// DefaultRunnerVersion is the chart version runner add uses. The service catalog entry picks Agent Substrate's
	// and the default runner's.
	DefaultRunnerVersion = "0.1.0"

	// SubstrateNamespace is the only namespace agent-substrate installs into.
	SubstrateNamespace = "ate-system"
	// SubstrateService is the name of the service the substrate global service creates on each cluster, which
	// runner services depend on.
	SubstrateService = "agent-substrate"
	// RunnerNamespace holds the runner releases; DevboxRunners themselves are cluster-scoped.
	RunnerNamespace   = "plrl-devbox"
	runnerHomeStorage = "Snapshot"

	// DeviceTag marks the clusters `plural devbox up` set up; the substrate global service targets it.
	DeviceTagName  = "plural.sh/devbox"
	DeviceTagValue = "byod"
)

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
		"home": map[string]any{"storage": runnerHomeStorage},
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
	// The operator then sizes instances against the disk too, so a device's disk can't fill with devboxes.
	if !r.Plan.DiskSize.IsZero() {
		spec["workerPool"].(map[string]any)["diskSize"] = r.Plan.DiskSize.String()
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
