// Package devboxes manages the local device and its Console runners.
package devboxes

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/pluralsh/plural-cli/pkg/devbox/state"
	"github.com/pluralsh/plural-cli/tui/components/page"
	"github.com/pluralsh/plural-cli/tui/navigation"
	"github.com/pluralsh/plural-cli/tui/theme"
)

type mode int

const (
	menu mode = iota
	form
	review
	running
	result
)

type Model struct {
	ctx                   context.Context
	theme                 theme.Theme
	device                *state.State
	pinnedContext         string
	defaults              bool
	actions               []action
	mode                  mode
	cursor, field, offset int
	width, height         int
	values                map[string]string
	input                 textinput.Model
	err                   error
	output                string
	session               *session
	cancel                context.CancelFunc
	follow, cancelling    bool
}

type finished struct {
	output string
	err    error
}

func New(ctx context.Context, t theme.Theme) Model {
	return Model{ctx: ctx, theme: t}
}

func (m *Model) Init(width, height int) {
	*m = New(m.ctx, m.theme)
	m.width, m.height = page.Size(width, height)
	m.reload()
}

func (m *Model) reload() {
	m.device, m.err = state.Load()
	m.pinnedContext = ""
	if m.device != nil && m.device.Mode == state.ModeExisting && m.device.Kubeconfig != "" {
		if cfg, err := clientcmd.LoadFromFile(m.device.Kubeconfig); err == nil {
			m.pinnedContext = cfg.CurrentContext
		} else {
			m.pinnedContext = "Unavailable · check saved kubeconfig"
		}
	}
	m.actions = actions(m.device)
	if m.defaults && m.device != nil && configuredDevice(m.device) {
		m.actions = defaultActions()
	} else {
		m.defaults = false
	}
	m.cursor = min(m.cursor, len(m.actions)-1)
}

func (m Model) Busy() bool      { return m.mode == running }
func (m Model) current() action { return m.actions[m.cursor] }

func (m Model) Update(msg tea.Msg) (Model, tea.Cmd) {
	if size, ok := msg.(tea.WindowSizeMsg); ok {
		m.width, m.height = page.Size(size.Width, size.Height)
		if m.mode == result || m.Busy() {
			m.scroll(0)
			if m.follow {
				m.scroll(len(m.output))
			}
		}
		return m, nil
	}
	if done, ok := msg.(finished); ok && m.Busy() {
		if strings.HasPrefix(m.current().command, "down") {
			m.cursor = 0
		}
		m.reload()
		m.err = errors.Join(done.err, m.err)
		m.output = strings.TrimSpace(ansi.Strip(done.output))
		m.mode, m.offset = result, 0
		if m.cancel != nil {
			m.cancel()
		}
		m.session, m.cancel = nil, nil
		if m.follow {
			m.scroll(len(m.output))
		}
		m.follow, m.cancelling = false, false
		return m, nil
	}
	if m.Busy() {
		return m.updateRun(msg)
	}
	key, ok := msg.(tea.KeyPressMsg)
	if m.mode == form {
		if ok {
			return m.edit(key)
		}
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		return m, cmd
	}
	if !ok {
		return m, nil
	}
	k := key.Keystroke()
	switch m.mode {
	case menu:
		return m.selectAction(k)
	case review:
		switch k {
		case "esc":
			m.mode = menu
		case "e":
			if len(m.current().fields) > 0 {
				return m.focus(0)
			}
		case "y":
			return m.run()
		}
	case result:
		switch k {
		case "esc", "enter":
			m.mode = menu
			m.output = ""
			m.reload()
		case "up", "k":
			m.scroll(-1)
		case "down", "j":
			m.scroll(1)
		case "pgup":
			m.scroll(-10)
		case "pgdown":
			m.scroll(10)
		case "end":
			m.scroll(len(m.output))
		case "home":
			m.offset = 0
		}
	}
	return m, nil
}

func (m *Model) scroll(delta int) {
	lines := m.resultLines(max(1, page.ContentWidth(m.width)-4))
	m.offset = min(max(0, m.offset+delta), max(0, len(lines)-max(1, m.height-7)))
}

func (m Model) selectAction(k string) (Model, tea.Cmd) {
	switch k {
	case "esc":
		if m.defaults {
			m.defaults = false
			m.reload()
			for i, a := range m.actions {
				if a.command == "defaults" {
					m.cursor = i
				}
			}
			return m, nil
		}
		return m, navigation.Navigate(navigation.Welcome)
	case "r":
		m.reload()
	case "up", "k":
		m.cursor = max(0, m.cursor-1)
	case "down", "j":
		m.cursor = min(len(m.actions)-1, m.cursor+1)
	case "enter":
		if m.err != nil {
			return m, nil
		}
		m.values = map[string]string{}
		a := m.current()
		if a.command == "defaults" {
			m.defaults, m.cursor, m.actions = true, 0, defaultActions()
			return m, nil
		}
		if a.command == "status" || a.command == "defaults get" {
			return m.run()
		}
		if len(a.fields) > 0 {
			return m.focus(0)
		}
		m.mode = review
	}
	return m, nil
}

func (m Model) focus(index int) (Model, tea.Cmd) {
	m.mode, m.field, m.err = form, index, nil
	key := m.current().fields[index]
	m.input = textinput.New()
	m.input.Placeholder = hints[key]
	m.input.Prompt = "› "
	m.input.SetWidth(max(1, page.ContentWidth(m.width)-30))
	m.input.SetValue(m.values[key])
	m.input.CursorEnd()
	cmd := m.input.Focus()
	return m, cmd
}

func (m Model) edit(key tea.KeyPressMsg) (Model, tea.Cmd) {
	a := m.current()
	field := a.fields[m.field]
	v := strings.TrimSpace(m.input.Value())
	m.err = nil
	switch key.Keystroke() {
	case "esc":
		m.mode = menu
	case "shift+tab", "up":
		if m.field > 0 {
			m.values[field] = v
			return m.focus(m.field - 1)
		}
	case "enter", "tab", "down", "ctrl+r":
		m.values[field] = v
		if key.Keystroke() != "ctrl+r" && m.field+1 < len(a.fields) {
			if m.err = validate(field, v); m.err != nil {
				return m, nil
			}
			return m.focus(m.field + 1)
		}
		return m.checkForm()
	default:
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(key)
		return m, cmd
	}
	return m, nil
}

func (m Model) checkForm() (Model, tea.Cmd) {
	a := m.current()
	for i, field := range a.fields {
		if err := validate(field, m.values[field]); err != nil {
			next, cmd := m.focus(i)
			next.err = err
			return next, cmd
		}
	}
	if a.command == "up --existing-cluster" && m.values["kubeconfig"] == "" && m.values["context"] == "" {
		next, cmd := m.focus(0)
		next.err = errors.New("provide a kubeconfig path or a Kubernetes context")
		return next, cmd
	}
	if a.command == "runner add" && m.device.Runner(m.values[runnerName]) != nil {
		next, cmd := m.focus(0)
		next.err = errors.New("this runner name is already in use")
		return next, cmd
	}
	if a.command == "runner remove" {
		r := m.device.Runner(m.values[runnerName])
		if r == nil || r.Catalog {
			m.err = errors.New("choose a listed non-catalog runner")
			return m, nil
		}
	}
	if a.command == "defaults set" && len(a.args(m.values)) == 3 {
		m.err = errors.New("enter at least one setting to update")
		return m, nil
	}
	m.mode = review
	return m, nil
}

// Use the running binary so a different plural on PATH cannot take over.
func (m Model) run() (Model, tea.Cmd) {
	exe, err := os.Executable()
	if err != nil {
		m.mode = result
		m.err = err
		return m, nil
	}
	var ctx context.Context
	var cancel context.CancelFunc
	if m.current().command == "status" || m.current().command == "defaults get" {
		ctx, cancel = context.WithTimeout(m.ctx, time.Minute)
	} else {
		ctx, cancel = context.WithCancel(m.ctx)
	}
	cmd := exec.CommandContext(ctx, exe, m.current().args(m.values)...)
	if runtime.GOOS != "windows" {
		cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	}
	cmd.WaitDelay = 5 * time.Second
	m.mode, m.cancel, m.follow = running, cancel, true
	m.err, m.output, m.offset = nil, "", 0
	return m, startSession(cmd, ctx, page.ContentWidth(m.width)-4)
}

func (m Model) summary() string {
	if m.err != nil && m.mode == menu {
		return "Cannot read device settings"
	}
	if m.device == nil {
		return "No device configured"
	}
	st := m.device
	parts := []string{string(st.Mode)}
	if st.Unregistered() {
		return strings.Join(append(parts, "Not registered"), " · ")
	}
	if st.Project != nil {
		parts = append(parts, st.Project.Name)
	}
	if st.Cluster != nil {
		parts = append(parts, st.Cluster.Handle)
	}
	parts = append(parts, fmt.Sprintf("Runners %d", len(st.Runners)))
	return strings.Join(parts, " · ")
}
