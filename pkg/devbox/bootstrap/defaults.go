package bootstrap

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	consoleclient "github.com/pluralsh/console/go/client"
	"k8s.io/apimachinery/pkg/api/resource"

	consoleerrors "github.com/pluralsh/plural-cli/pkg/console/errors"
	"github.com/pluralsh/plural-cli/pkg/devbox/naming"
	"github.com/pluralsh/plural-cli/pkg/devbox/state"
)

// RunnerDefaults are the runner settings a project's devices share, kept in a service context of the project
// (naming.RunnerDefaults). runner add uses them where no flag is given, and the default runner only their sizes, as the
// service catalog sets its agents, image and SCM connections. Sizing that depends on the device (how
// many devboxes run at once, the disk budget, the sandbox) stays per device. Deleting the project deletes them.
type RunnerDefaults struct {
	Agents         []string `json:"agents,omitempty"`
	Image          string   `json:"image,omitempty"`
	SCMConnections []string `json:"scmConnections,omitempty"`
	CPU            string   `json:"cpu,omitempty"`
	Memory         string   `json:"memory,omitempty"`
	Disk           string   `json:"disk,omitempty"`
}

// Agents are the coding agents a DevboxRunner accepts (its CRD's enum).
var Agents = []string{"claude", "codex", "opencode", "gemini", "pi"}

// ValidateAgents checks each agent is one a DevboxRunner accepts.
func ValidateAgents(agents []string) error {
	for _, a := range agents {
		if !slices.Contains(Agents, a) {
			return fmt.Errorf("unknown agent %q, expected one of %s", a, strings.Join(Agents, ", "))
		}
	}
	return nil
}

// Validate checks the agents are known and the sizes parse and are positive.
func (d RunnerDefaults) Validate() error {
	if err := ValidateAgents(d.Agents); err != nil {
		return err
	}
	for name, v := range map[string]string{"cpu": d.CPU, "memory": d.Memory, "disk": d.Disk} {
		if v == "" {
			continue
		}
		q, err := resource.ParseQuantity(v)
		if err != nil {
			return fmt.Errorf("%s %q: %w", name, v, err)
		}
		if q.Sign() <= 0 {
			return fmt.Errorf("%s must be more than zero, got %s", name, v)
		}
	}
	return nil
}

// RunnerDefaults reads project's shared runner settings, or returns nil when it has none.
func (b *Bootstrapper) RunnerDefaults(project *state.Project) (*RunnerDefaults, error) {
	name := naming.RunnerDefaults(project.ID)
	ctx, err := b.runnerDefaultsContext(project)
	if err != nil || ctx == nil {
		return nil, err
	}
	data, err := json.Marshal(ctx.Configuration)
	if err != nil {
		return nil, err
	}
	d := &RunnerDefaults{}
	if err := json.Unmarshal(data, d); err != nil {
		return nil, fmt.Errorf("service context %s: %w", name, err)
	}
	if err := d.Validate(); err != nil {
		return nil, fmt.Errorf("service context %s: %w", name, err)
	}
	return d, nil
}

// runnerDefaultsContext returns project's runner defaults service context, or nil when there's none. Names are
// global, so it refuses a context of that name in another project.
func (b *Bootstrapper) runnerDefaultsContext(project *state.Project) (*consoleclient.ServiceContextFragment, error) {
	name := naming.RunnerDefaults(project.ID)
	ctx, err := b.Console.GetServiceContext(name)
	if consoleerrors.NotFound(err) || (err == nil && ctx == nil) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading service context %s: %w", name, err)
	}
	if ctx.Project == nil || ctx.Project.ID != project.ID {
		return nil, fmt.Errorf("service context %s doesn't belong to project %s", name, project.Name)
	}
	return ctx, nil
}

// SaveRunnerDefaults writes project's shared runner settings, replacing what was there. Saving would move a
// context of the same name from another project into this one, so that's refused first, whatever the old settings
// hold.
func (b *Bootstrapper) SaveRunnerDefaults(project *state.Project, d RunnerDefaults) error {
	if err := d.Validate(); err != nil {
		return err
	}
	data, err := json.Marshal(d)
	if err != nil {
		return err
	}
	if _, err := b.runnerDefaultsContext(project); err != nil {
		return err
	}
	name := naming.RunnerDefaults(project.ID)
	if _, err := b.Console.SaveServiceContext(name, consoleclient.ServiceContextAttributes{
		ProjectID:     &project.ID,
		Configuration: new(string(data)),
	}); err != nil {
		return fmt.Errorf("saving service context %s: %w", name, err)
	}
	return nil
}
