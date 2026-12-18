// Package app composes the root Bubble Tea model and runs the TUI process.
package app

import (
	"context"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	accessbridge "github.com/pluralsh/plural-cli/pkg/bridge/access"
	agentsbridge "github.com/pluralsh/plural-cli/pkg/bridge/agents"
	aibridge "github.com/pluralsh/plural-cli/pkg/bridge/ai"
	clustersbridge "github.com/pluralsh/plural-cli/pkg/bridge/clusters"
	edgebridge "github.com/pluralsh/plural-cli/pkg/bridge/edge"
	notificationsbridge "github.com/pluralsh/plural-cli/pkg/bridge/notifications"
	pipelinesbridge "github.com/pluralsh/plural-cli/pkg/bridge/pipelines"
	providersbridge "github.com/pluralsh/plural-cli/pkg/bridge/providers"
	pullrequestsbridge "github.com/pluralsh/plural-cli/pkg/bridge/pullrequests"
	repositoriesbridge "github.com/pluralsh/plural-cli/pkg/bridge/repositories"
	servicesbridge "github.com/pluralsh/plural-cli/pkg/bridge/services"
	stacksbridge "github.com/pluralsh/plural-cli/pkg/bridge/stacks"
	welcomebridge "github.com/pluralsh/plural-cli/pkg/bridge/welcome"
	workbenchesbridge "github.com/pluralsh/plural-cli/pkg/bridge/workbenches"
	"github.com/pluralsh/plural-cli/tui/navigation"
	accessscreen "github.com/pluralsh/plural-cli/tui/screens/access"
	agentsscreen "github.com/pluralsh/plural-cli/tui/screens/agents"
	aiscreen "github.com/pluralsh/plural-cli/tui/screens/ai"
	clustersscreen "github.com/pluralsh/plural-cli/tui/screens/clusters"
	deploymentsscreen "github.com/pluralsh/plural-cli/tui/screens/deployments"
	devboxscreen "github.com/pluralsh/plural-cli/tui/screens/devboxes"
	diagnosticsscreen "github.com/pluralsh/plural-cli/tui/screens/diagnostics"
	downscreen "github.com/pluralsh/plural-cli/tui/screens/down"
	edgescreen "github.com/pluralsh/plural-cli/tui/screens/edge"
	notificationsscreen "github.com/pluralsh/plural-cli/tui/screens/notifications"
	pipelinesscreen "github.com/pluralsh/plural-cli/tui/screens/pipelines"
	providersscreen "github.com/pluralsh/plural-cli/tui/screens/providers"
	pullrequestsscreen "github.com/pluralsh/plural-cli/tui/screens/pullrequests"
	repositoriesscreen "github.com/pluralsh/plural-cli/tui/screens/repositories"
	servicesscreen "github.com/pluralsh/plural-cli/tui/screens/services"
	stacksscreen "github.com/pluralsh/plural-cli/tui/screens/stacks"
	upscreen "github.com/pluralsh/plural-cli/tui/screens/up"
	welcomescreen "github.com/pluralsh/plural-cli/tui/screens/welcome"
	workbenchesscreen "github.com/pluralsh/plural-cli/tui/screens/workbenches"
	"github.com/pluralsh/plural-cli/tui/theme"
)

// Dependencies contains the services required by TUI screens.
type Dependencies struct {
	Welcome       welcomebridge.Loader
	Access        accessbridge.Manager
	Services      servicesbridge.Loader
	Clusters      clustersbridge.Loader
	Repositories  repositoriesbridge.Loader
	Pipelines     pipelinesbridge.Loader
	Notifications notificationsbridge.Loader
	Providers     providersbridge.Loader
	Stacks        stacksbridge.Loader
	PullRequests  pullrequestsbridge.Loader
	Agents        agentsbridge.Loader
	Workbenches   workbenchesbridge.Loader
	AI            aibridge.Client
	Edge          edgebridge.Loader
}

// Model is the root TUI model. It owns global input and delegates screen state
// to the active screen model.
type Model struct {
	width  int
	height int

	theme theme.Theme
	home  key.Binding
	quit  key.Binding

	welcome       welcomescreen.Model
	access        accessscreen.Model
	diagnostics   diagnosticsscreen.Model
	deployments   deploymentsscreen.Model
	services      servicesscreen.Model
	clusters      clustersscreen.Model
	repositories  repositoriesscreen.Model
	pipelines     pipelinesscreen.Model
	notifications notificationsscreen.Model
	providers     providersscreen.Model
	stacks        stacksscreen.Model
	pullrequests  pullrequestsscreen.Model
	ai            aiscreen.Model
	agents        agentsscreen.Model
	workbenches   workbenchesscreen.Model
	up            upscreen.Model
	down          downscreen.Model
	devboxes      devboxscreen.Model
	edge          edgescreen.Model
	route         navigation.Route
}

// New composes the root model with caller-provided dependencies.
func New(ctx context.Context, t theme.Theme, dependencies Dependencies) Model {
	return Model{
		theme:         t,
		welcome:       welcomescreen.New(ctx, dependencies.Welcome, t),
		access:        accessscreen.New(ctx, dependencies.Access, t),
		diagnostics:   diagnosticsscreen.New(ctx, dependencies.Welcome, t),
		deployments:   deploymentsscreen.New(ctx, t, ""),
		services:      servicesscreen.New(ctx, dependencies.Services, t),
		clusters:      clustersscreen.New(ctx, dependencies.Clusters, t),
		repositories:  repositoriesscreen.New(ctx, dependencies.Repositories, t),
		pipelines:     pipelinesscreen.New(ctx, dependencies.Pipelines, t),
		notifications: notificationsscreen.New(ctx, dependencies.Notifications, t),
		providers:     providersscreen.New(ctx, dependencies.Providers, t),
		stacks:        stacksscreen.New(ctx, dependencies.Stacks, t),
		pullrequests:  pullrequestsscreen.New(ctx, dependencies.PullRequests, t),
		ai:            aiscreen.New(ctx, dependencies.AI, t),
		agents:        agentsscreen.New(ctx, dependencies.Agents, t),
		workbenches:   workbenchesscreen.New(ctx, dependencies.Workbenches, t),
		up:            upscreen.New(ctx, t, dependencies.Access),
		down:          downscreen.New(ctx, t),
		devboxes:      devboxscreen.New(ctx, t),
		edge:          edgescreen.New(ctx, dependencies.Edge, t),
		route:         navigation.Welcome,
		home:          key.NewBinding(key.WithKeys("ctrl+g"), key.WithHelp("ctrl+g", "home")),
		quit: key.NewBinding(
			key.WithKeys("ctrl+c"),
			key.WithHelp("ctrl+c", "quit"),
		),
	}
}

func (m Model) Init() tea.Cmd { return m.welcome.Init() }

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case navigation.NavigateMsg:
		return m.navigateTo(msg.Route)
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
	case tea.KeyPressMsg:
		if key.Matches(msg, m.home) {
			return m.goHome()
		}
		if key.Matches(msg, m.quit) {
			if m.route == navigation.Devboxes && m.devboxes.Busy() {
				return m.updateActive(msg)
			}
			if m.route == navigation.Access && m.access.HasCancellableOperation() {
				var cmd tea.Cmd
				m.access, cmd = m.access.Update(msg)
				return m, cmd
			}
			if m.route == navigation.AI && m.ai.HasCancellableOperation() {
				var cmd tea.Cmd
				m.ai, cmd = m.ai.Update(msg)
				return m, cmd
			}
			return m, tea.Quit
		}
	}
	return m.updateActive(msg)
}

// Only the active screen receives asynchronous results. Keep operations that
// cannot be cancelled on screen until their final messages have arrived.
func (m Model) canGoHome() bool {
	switch m.route {
	case navigation.Devboxes:
		return !m.devboxes.Busy()
	case navigation.Up:
		return m.up.CanGoHome()
	case navigation.Down:
		return m.down.CanGoHome()
	case navigation.Edge:
		return m.edge.CanGoHome()
	case navigation.Services:
		return m.services.CanGoHome()
	case navigation.Stacks:
		return m.stacks.CanGoHome()
	case navigation.PullRequests:
		return m.pullrequests.CanGoHome()
	case navigation.Workbenches:
		return m.workbenches.CanGoHome()
	default:
		return true
	}
}

func (m Model) goHome() (tea.Model, tea.Cmd) {
	if !m.canGoHome() {
		return m, nil
	}
	switch m.route {
	case navigation.Welcome:
		m.welcome.CloseHelp()
		return m, nil
	case navigation.Up:
		m.up = m.up.Reset()
	case navigation.Edge:
		m.edge = m.edge.Reset()
	case navigation.Access:
		m.access = m.access.Reset()
	case navigation.AI:
		m.ai = m.ai.CloseChat()
	}
	return m.navigateTo(navigation.Welcome)
}

func (m Model) navigateTo(route navigation.Route) (Model, tea.Cmd) {
	m.route = route
	switch route {
	case navigation.Devboxes:
		m.devboxes.Init(m.width, m.height)
		return m, nil
	case navigation.Access:
		m.access, _ = m.access.Update(tea.WindowSizeMsg{Width: m.width, Height: m.height})
		return m, m.access.Init()
	case navigation.Diagnostics:
		return m, m.diagnostics.Init()
	case navigation.Deployments:
		m.deployments.SetConsoleURL(m.welcome.Snapshot().Console.URL)
		return m, m.deployments.Init()
	case navigation.Services:
		return m, m.services.Init()
	case navigation.Clusters:
		return m, m.clusters.Init()
	case navigation.Repositories:
		return m, m.repositories.Init()
	case navigation.Pipelines:
		return m, m.pipelines.Init()
	case navigation.Notifications:
		return m, m.notifications.Init()
	case navigation.Providers:
		return m, m.providers.Init()
	case navigation.Stacks:
		return m, m.stacks.Init()
	case navigation.PullRequests:
		return m, m.pullrequests.Init()
	case navigation.AI:
		return m, m.ai.Init()
	case navigation.Agents:
		return m, m.agents.Init()
	case navigation.Workbenches:
		return m, m.workbenches.Init()
	case navigation.Up:
		m.up, _ = m.up.Update(tea.WindowSizeMsg{Width: m.width, Height: m.height})
		return m, m.up.Init()
	case navigation.Down:
		m.down = m.down.Reset()
		m.down, _ = m.down.Update(tea.WindowSizeMsg{Width: m.width, Height: m.height})
		return m, m.down.Init()
	case navigation.Edge:
		m.edge, _ = m.edge.Update(tea.WindowSizeMsg{Width: m.width, Height: m.height})
		return m, m.edge.Init()
	default:
		return m, m.welcome.Init()
	}
}

func (m Model) updateActive(msg tea.Msg) (Model, tea.Cmd) {
	var cmd tea.Cmd
	switch m.route {
	case navigation.Devboxes:
		m.devboxes, cmd = m.devboxes.Update(msg)
	case navigation.Access:
		m.access, cmd = m.access.Update(msg)
	case navigation.Diagnostics:
		m.diagnostics, cmd = m.diagnostics.Update(msg)
	case navigation.Deployments:
		m.deployments, cmd = m.deployments.Update(msg)
	case navigation.Services:
		m.services, cmd = m.services.Update(msg)
	case navigation.Clusters:
		m.clusters, cmd = m.clusters.Update(msg)
	case navigation.Repositories:
		m.repositories, cmd = m.repositories.Update(msg)
	case navigation.Pipelines:
		m.pipelines, cmd = m.pipelines.Update(msg)
	case navigation.Notifications:
		m.notifications, cmd = m.notifications.Update(msg)
	case navigation.Providers:
		m.providers, cmd = m.providers.Update(msg)
	case navigation.Stacks:
		m.stacks, cmd = m.stacks.Update(msg)
	case navigation.PullRequests:
		m.pullrequests, cmd = m.pullrequests.Update(msg)
	case navigation.AI:
		m.ai, cmd = m.ai.Update(msg)
	case navigation.Agents:
		m.agents, cmd = m.agents.Update(msg)
	case navigation.Workbenches:
		m.workbenches, cmd = m.workbenches.Update(msg)
	case navigation.Up:
		m.up, cmd = m.up.Update(msg)
	case navigation.Down:
		m.down, cmd = m.down.Update(msg)
	case navigation.Edge:
		m.edge, cmd = m.edge.Update(msg)
	default:
		m.welcome, cmd = m.welcome.Update(msg)
	}
	return m, cmd
}
