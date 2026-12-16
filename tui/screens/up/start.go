package up

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/pkg/browser"

	"github.com/pluralsh/plural-cli/pkg/bridge"
	"github.com/pluralsh/plural-cli/pkg/config"
	"github.com/pluralsh/plural-cli/tui/components/page"
)

// appAccess uses the same profile store and device login as the Access screen.
type appAccess interface {
	ActiveApp(context.Context) (config.Config, error)
	BeginDeviceLogin(context.Context, string) (bridge.DeviceAuthorization, error)
	CompleteDeviceLogin(context.Context, string, bridge.DeviceAuthorization, string) (bridge.Profile, error)
}

type startup struct {
	access   appAccess
	verify   func(context.Context, config.Config) (string, error)
	check    func(context.Context, bool, bool) error
	openURL  func(string) error
	profile  config.Config
	restore  func()
	pending  context.Context
	cancel   context.CancelFunc
	loginURL string
	progress string
}

type profileMsg struct {
	ctx      context.Context
	profile  config.Config
	verified bool
	err      error
}
type deviceMsg struct {
	ctx    context.Context
	device bridge.DeviceAuthorization
	err    error
}
type workspaceMsg struct {
	ctx context.Context
	err error
}

func verifyProfile(ctx context.Context, conf config.Config) (string, error) {
	return (bridge.PluralAuthFactory{}).New(ctx, conf.Endpoint, conf.Token).CurrentIdentity(ctx)
}

func (s *startup) stop() {
	if s.cancel != nil {
		s.cancel()
	}
	s.pending, s.cancel, s.progress, s.loginURL = nil, nil, "", ""
}

func (s *startup) begin(parent context.Context, label string) context.Context {
	s.stop()
	s.pending, s.cancel = context.WithCancel(parent)
	s.progress = label
	return s.pending
}

func (m Model) backToSignIn(err error) (Model, tea.Cmd) {
	m.start.stop()
	if m.start.restore != nil {
		m.start.restore()
		m.start.restore = nil
	}
	m.err, m.mode, m.cursor = err, modeSignIn, 0
	m.resetConsoleInput()
	return m, nil
}

func (m Model) loadProfile() (Model, tea.Cmd) {
	m.mode = modeSignIn
	if m.start.access == nil {
		m.err = fmt.Errorf("plural sign-in is unavailable")
		return m, nil
	}
	ctx := m.start.begin(m.ctx, "Looking for a Plural profile…")
	return m, func() tea.Msg {
		conf, err := m.start.access.ActiveApp(ctx)
		return profileMsg{ctx: ctx, profile: conf, err: err}
	}
}

func (m Model) updateSignIn(action keyAction, key tea.KeyPressMsg) (Model, tea.Cmd) {
	if action == keyActionBack {
		if m.start.pending != nil {
			return m.backToSignIn(nil)
		}
		m.start.profile = config.Config{}
		m.mode, m.err, m.cursor = modeSelectFlow, nil, 0
		for i, f := range m.flows {
			if f.ID == m.flow.ID {
				m.cursor = i
			}
		}
		return m, nil
	}
	if m.start.pending != nil || m.start.access == nil {
		return m, nil
	}
	if keyText(key) == "n" || (action == keyActionConfirm && m.start.profile.Token == "") {
		m.err = nil
		ctx := m.start.begin(m.ctx, "Starting browser sign-in…")
		return m, func() tea.Msg {
			device, err := m.start.access.BeginDeviceLogin(ctx, m.start.profile.Endpoint)
			return deviceMsg{ctx: ctx, device: device, err: err}
		}
	}
	if action != keyActionConfirm {
		return m, nil
	}
	m.err = nil
	ctx := m.start.begin(m.ctx, "Verifying your Plural profile…")
	return m, func() tea.Msg {
		conf := m.start.profile
		email, err := m.start.verify(ctx, conf)
		if err == nil && (email == "" || (conf.Email != "" && !strings.EqualFold(conf.Email, email))) {
			err = fmt.Errorf("profile identity mismatch")
		}
		conf.Email = email
		return profileMsg{ctx: ctx, profile: conf, verified: true, err: err}
	}
}

func (m Model) applyDevice(msg deviceMsg) (Model, tea.Cmd) {
	if m.mode != modeSignIn || msg.ctx != m.start.pending {
		return m, nil
	}
	u, err := url.Parse(msg.device.LoginURL)
	if msg.err != nil || err != nil || u.Scheme != "https" || u.Host == "" || msg.device.DeviceToken == "" {
		return m.backToSignIn(fmt.Errorf("could not start sign-in. Check your connection and try again"))
	}
	ctx := m.start.begin(m.ctx, "Waiting for browser approval…")
	m.start.loginURL = msg.device.LoginURL
	return m, func() tea.Msg {
		open := m.start.openURL
		if open == nil {
			open = browser.OpenURL
		}
		if ctx.Err() == nil {
			_ = open(msg.device.LoginURL)
		}
		loginCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		profile, err := m.start.access.CompleteDeviceLogin(loginCtx, "default", msg.device, m.start.profile.Endpoint)
		if err != nil {
			return profileMsg{ctx: ctx, verified: true, err: err}
		}
		conf, err := m.start.access.ActiveApp(loginCtx)
		if err == nil && (conf.Email != profile.Email || conf.Endpoint != profile.Endpoint) {
			err = fmt.Errorf("the selected profile changed during login")
		}
		return profileMsg{ctx: ctx, profile: conf, verified: true, err: err}
	}
}

func (m Model) applyProfile(msg profileMsg) (Model, tea.Cmd) {
	if m.mode != modeSignIn || msg.ctx != m.start.pending {
		return m, nil
	}
	m.start.stop()
	if !msg.verified {
		m.start.profile = msg.profile
		if msg.err != nil {
			m.start.profile.Token = ""
			m.err = fmt.Errorf("could not read the saved profile. Sign in again to continue")
		}
		return m, nil
	}
	if msg.err != nil || msg.profile.Token == "" || msg.profile.Email == "" {
		return m.backToSignIn(fmt.Errorf("could not verify your Plural account. Retry or press n to sign in"))
	}
	m.start.profile = msg.profile
	m.start.restore = config.Use(msg.profile)
	if m.flow.Cloud {
		return m.beginLoadInstances()
	}
	return m.afterLogin()
}

func (m Model) afterLogin() (Model, tea.Cmd) {
	if m.flow.DryRun {
		return m.beginWorkspace()
	}
	m.mode, m.cursor, m.err = modeIgnorePreflights, 0, nil
	if m.ignorePreflights {
		m.cursor = 1
	}
	return m, nil
}

func (m Model) beginWorkspace() (Model, tea.Cmd) {
	m.mode, m.err = modeWorkspace, nil
	ctx := m.start.begin(m.ctx, "Checking dependencies and Git repository…")
	return m, func() tea.Msg {
		return workspaceMsg{ctx, m.start.check(ctx, m.flow.DryRun, m.ignorePreflights)}
	}
}

func (m Model) applyWorkspace(msg workspaceMsg) (Model, tea.Cmd) {
	if m.mode != modeWorkspace || msg.ctx != m.start.pending {
		return m, nil
	}
	m.start.stop()
	if msg.err != nil {
		m.err = msg.err
		return m, nil
	}
	return m.openWorkspace()
}

func (m Model) backToLogin() (Model, tea.Cmd) {
	if m.flow.Cloud {
		return m.beginConsoleLogin()
	}
	return m.backToSignIn(nil)
}

func (m Model) backToChecks() (Model, tea.Cmd) {
	m.start.stop()
	m.err = nil
	if m.flow.DryRun {
		return m.backToLogin()
	}
	return m.afterLogin()
}

func (m Model) viewStartup(width int) (string, string) {
	title, help := "Plural sign-in", "enter sign in · esc back"
	lines := []string{"Mode      " + m.flow.Title, ""}
	switch {
	case m.mode == modeWorkspace:
		title, help = "Workspace checks", "enter retry · esc back"
		if m.flow.DryRun {
			lines = append(lines, "Dry-run requires Git and an existing repository.")
		} else {
			lines = append(lines, "Checking Git, Terraform and access to your repository.")
		}
	case m.start.pending == nil:
		lines = append(lines, "Endpoint  "+m.start.profile.BaseUrl(), "")
		if m.start.profile.Token != "" {
			who := m.start.profile.Email
			if who == "" {
				who = "Saved Plural profile"
			}
			lines = append(lines, "Account   "+who, "", "Use this account for setup?")
			help = "enter continue · n sign in with another account · esc back"
		} else {
			lines = append(lines, "Sign in to Plural before setting up your workspace.", "",
				"Press Enter to open your browser and approve sign-in.",
				"Your profile will be saved in Access.")
		}
	}
	if m.start.pending != nil {
		help = "esc cancel"
		lines = append(lines, m.start.progress)
		if m.start.loginURL != "" {
			lines = append(lines, "", "If your browser did not open, visit this link:", "")
			lines = append(lines, strings.Split(ansi.Hardwrap(m.start.loginURL, width-4, false), "\n")...)
		}
	}
	if m.err != nil {
		lines = append(lines, "")
		message := ansi.Strip(m.err.Error())
		if len(message) > 0 && message[0] >= 'a' && message[0] <= 'z' {
			message = strings.ToUpper(message[:1]) + message[1:]
		}
		for _, line := range strings.Split(ansi.Wordwrap(message, width-5, ""), "\n") {
			lines = append(lines, m.theme.Danger.Render(line))
		}
	}
	return page.Panel(m.theme, title, lines, width, 16, true), help
}
