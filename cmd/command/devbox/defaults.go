package devbox

import (
	"fmt"
	"os"
	"strings"

	"github.com/urfave/cli"

	"github.com/pluralsh/plural-cli/pkg/devbox/bootstrap"
	"github.com/pluralsh/plural-cli/pkg/devbox/naming"
	"github.com/pluralsh/plural-cli/pkg/devbox/state"
)

// defaultsFlags are the runner settings a project's devices can share. Device-specific sizing (--max-instances,
// --disk-budget, --sandbox) isn't among them.
var defaultsFlags = []cli.Flag{
	cli.StringSliceFlag{Name: "agent", Usage: "coding agent for devboxes (claude, codex, opencode, gemini, pi); repeatable, the first is the default"},
	cli.StringFlag{Name: "image", Usage: "devbox environment image"},
	cli.StringSliceFlag{Name: "scm-connection", Usage: "Console SCM connection devboxes may use for git credentials; repeatable"},
	cli.StringFlag{Name: "cpu", Usage: "CPU per devbox"},
	cli.StringFlag{Name: "memory", Usage: "memory per devbox"},
	cli.StringFlag{Name: "disk", Usage: "disk per devbox"},
	cli.BoolFlag{Name: "clear", Usage: "drop the settings not given in this command instead of keeping them"},
}

// defaultsSetup is the state and Console client the defaults commands need: this machine's project.
func (p *Plural) defaultsSetup(c *cli.Context) (*state.State, *bootstrap.Bootstrapper, error) {
	st, err := loadSetup()
	if err != nil {
		return nil, nil, err
	}
	if err := p.InitConsoleClient(c.String("token"), c.String("url")); err != nil {
		return nil, nil, err
	}
	if p.ConsoleClient.Url() != st.ConsoleURL {
		return nil, nil, fmt.Errorf("this machine is set up with %s, not %s", st.ConsoleURL, p.ConsoleClient.Url())
	}
	return st, &bootstrap.Bootstrapper{Console: p.ConsoleClient, Out: os.Stdout}, nil
}

func (p *Plural) handleDefaultsGet(c *cli.Context) error {
	st, b, err := p.defaultsSetup(c)
	if err != nil {
		return err
	}
	d, err := b.RunnerDefaults(st.Project)
	if err != nil {
		return err
	}
	if d == nil {
		fmt.Printf("Project %s has no shared runner settings. Set them with plural devbox defaults set.\n", st.Project.Name)
		return nil
	}
	fmt.Printf("Shared runner settings of project %s (service context %s):\n", st.Project.Name, naming.RunnerDefaults(st.Project.ID))
	printDefaults(*d)
	return nil
}

func (p *Plural) handleDefaultsSet(c *cli.Context) error {
	st, b, err := p.defaultsSetup(c)
	if err != nil {
		return err
	}
	var existing *bootstrap.RunnerDefaults
	if !c.Bool("clear") {
		if existing, err = b.RunnerDefaults(st.Project); err != nil {
			return fmt.Errorf("%w (add --clear to replace the saved settings)", err)
		}
	}
	d := mergeDefaults(c, existing)
	if err := b.SaveRunnerDefaults(st.Project, d); err != nil {
		return fmt.Errorf("%w (saving them needs write access to project %s)", err, st.Project.Name)
	}
	fmt.Printf("Saved the shared runner settings of project %s. New runners on its devices use them where no flag is given, "+
		"except that the default runner takes only cpu, memory and disk (its agents, image and SCM connections come from the service catalog):\n", st.Project.Name)
	printDefaults(d)
	return nil
}

// mergeDefaults sets the settings given as flags over existing ones. Without existing settings (none saved yet, or
// --clear), only the flags count.
func mergeDefaults(c *cli.Context, existing *bootstrap.RunnerDefaults) bootstrap.RunnerDefaults {
	var d bootstrap.RunnerDefaults
	if existing != nil {
		d = *existing
	}
	if v := c.StringSlice("agent"); len(v) > 0 {
		d.Agents = v
	}
	if v := c.StringSlice("scm-connection"); len(v) > 0 {
		d.SCMConnections = v
	}
	for flag, target := range map[string]*string{"image": &d.Image, "cpu": &d.CPU, "memory": &d.Memory, "disk": &d.Disk} {
		if v := c.String(flag); v != "" {
			*target = v
		}
	}
	return d
}

func printDefaults(d bootstrap.RunnerDefaults) {
	line := func(name, value string) {
		if value == "" {
			value = "(built-in default)"
		}
		fmt.Printf("  %-16s %s\n", name+":", value)
	}
	line("agents", strings.Join(d.Agents, ", "))
	line("image", d.Image)
	line("scm connections", strings.Join(d.SCMConnections, ", "))
	line("cpu", d.CPU)
	line("memory", d.Memory)
	line("disk", d.Disk)
}
