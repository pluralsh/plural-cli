package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"

	welcomebridge "github.com/pluralsh/plural-cli/pkg/bridge/welcome"
	"github.com/pluralsh/plural-cli/tui/navigation"
	"github.com/pluralsh/plural-cli/tui/theme"
)

type welcomeLoaderFunc func(context.Context) (welcomebridge.Snapshot, error)

func (f welcomeLoaderFunc) Load(ctx context.Context) (welcomebridge.Snapshot, error) { return f(ctx) }

func TestViewTerminalColors(t *testing.T) {
	plain := New(t.Context(), theme.New(colorprofile.ASCII), Dependencies{}).View()
	if plain.ForegroundColor != nil || plain.BackgroundColor != nil {
		t.Fatal("no-color mode must preserve the terminal's default colors")
	}

	palette := theme.New(colorprofile.TrueColor)
	colored := New(t.Context(), palette, Dependencies{}).View()
	if colored.ForegroundColor != palette.Colors.Text || colored.BackgroundColor != palette.Colors.Background {
		t.Fatal("color mode must apply the theme's foreground and background")
	}
}

func TestModelHandlesResizeAndQuit(t *testing.T) {
	model := New(t.Context(), theme.New(colorprofile.ASCII), Dependencies{})
	updated, cmd := model.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	if cmd != nil {
		t.Fatal("resize returned a command")
	}
	resized := updated.(Model)
	if resized.width != 100 || resized.height != 30 {
		t.Fatalf("size = %dx%d", resized.width, resized.height)
	}

	_, cmd = resized.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if cmd == nil {
		t.Fatal("quit key did not return a command")
	}
	if msg := cmd(); msg == nil {
		t.Fatal("quit command returned nil")
	}
}

func TestHomeShortcutOnEveryRoute(t *testing.T) {
	routes := []navigation.Route{
		navigation.Up, navigation.Down, navigation.Edge, navigation.Devboxes, navigation.Access, navigation.Diagnostics,
		navigation.Deployments, navigation.Services, navigation.Clusters, navigation.Repositories,
		navigation.Pipelines, navigation.Notifications, navigation.Providers, navigation.Stacks,
		navigation.PullRequests, navigation.AI, navigation.Agents, navigation.Workbenches,
	}
	for _, route := range routes {
		t.Run(string(route), func(t *testing.T) {
			m := New(t.Context(), theme.New(colorprofile.ASCII), Dependencies{})
			m.width, m.height = 80, 24
			routed, _ := m.Update(navigation.NavigateMsg{Route: route})
			view := ansi.Strip(routed.View().Content)
			lines := strings.Split(view, "\n")
			footer := lines[len(lines)-1]
			if len(lines) > m.height || lipgloss.Width(footer) > m.width || !strings.Contains(footer, "ctrl+g home · ctrl+c quit") {
				t.Fatalf("unexpected footer on row %d: %s", len(lines), footer)
			}
			home, _ := routed.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
			if home.(Model).route != navigation.Welcome || !strings.Contains(home.View().Content, "Choose an area") {
				t.Fatalf("Ctrl+G did not return home from %s", route)
			}
		})
	}
}

func TestHomeClosesHelpWithoutOpeningDiagnostics(t *testing.T) {
	m := New(t.Context(), theme.New(colorprofile.ASCII), Dependencies{})
	help, _ := m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	if !strings.Contains(help.View().Content, "ctrl+g home") {
		t.Fatal("missing shortcut in Help")
	}
	home, cmd := help.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	if cmd != nil || !strings.Contains(home.View().Content, "Choose an area") {
		t.Fatal("Ctrl+G should close Help without navigating elsewhere")
	}
	_, cmd = home.Update(tea.KeyPressMsg{Code: 'g', Text: "g"})
	if cmd == nil || cmd().(navigation.NavigateMsg).Route != navigation.Diagnostics {
		t.Fatal("plain g should still open Diagnostics")
	}
}

func TestHomeResetsUpAndKeepsEscapeLocal(t *testing.T) {
	m := New(t.Context(), theme.New(colorprofile.ASCII), Dependencies{})
	up, _ := m.Update(navigation.NavigateMsg{Route: navigation.Up})
	signIn, _ := up.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(signIn.View().Content, "Plural sign-in") {
		t.Fatal("expected the sign-in step")
	}
	back, _ := signIn.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if back.(Model).route != navigation.Up || !strings.Contains(back.View().Content, "Setup mode") {
		t.Fatal("Escape should return one step within Up")
	}
	home, _ := signIn.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	if home.(Model).route != navigation.Welcome {
		t.Fatal("Ctrl+G should leave Up from sign-in")
	}
	reopened, _ := home.Update(navigation.NavigateMsg{Route: navigation.Up})
	if !strings.Contains(reopened.View().Content, "Setup mode") {
		t.Fatal("Up reopened at a stale step")
	}
}

func TestHomeCannotAbandonDestroy(t *testing.T) {
	t.Setenv("PLURAL_DOWN_AFFIRM_DESTROY", "")
	m := New(t.Context(), theme.New(colorprofile.ASCII), Dependencies{})
	down, _ := m.Update(navigation.NavigateMsg{Route: navigation.Down})
	confirm, _ := down.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	// Deliberately do not run the destroy command returned by Update.
	running, _ := confirm.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	next, cmd := running.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	got := next.(Model)
	if cmd != nil || got.route != navigation.Down || got.down.ModeName() != "destroying" ||
		!strings.Contains(got.View().Content, "ctrl+g locked") {
		t.Fatal("Ctrl+G must keep the active destroy and its logs on screen")
	}
}

func TestModelRoutesScreensWithoutRebuildingShell(t *testing.T) {
	model := New(t.Context(), theme.New(colorprofile.ASCII), Dependencies{})
	updated, _ := model.Update(navigation.NavigateMsg{Route: navigation.Diagnostics})
	routed := updated.(Model)
	if routed.route != navigation.Diagnostics || !strings.Contains(routed.View().Content, "Diagnostics") {
		t.Fatalf("route/view = %q\n%s", routed.route, routed.View().Content)
	}
	updated, _ = routed.Update(navigation.NavigateMsg{Route: navigation.Deployments})
	routed = updated.(Model)
	if routed.route != navigation.Deployments || !strings.Contains(routed.View().Content, "CD / Deployments") {
		t.Fatalf("deployments route/view = %q\n%s", routed.route, routed.View().Content)
	}
	updated, _ = routed.Update(navigation.NavigateMsg{Route: navigation.Services})
	routed = updated.(Model)
	if routed.route != navigation.Services || !strings.Contains(routed.View().Content, "Services") {
		t.Fatalf("services route/view = %q\n%s", routed.route, routed.View().Content)
	}
	updated, _ = routed.Update(navigation.NavigateMsg{Route: navigation.Clusters})
	routed = updated.(Model)
	if routed.route != navigation.Clusters || !strings.Contains(routed.View().Content, "Clusters") {
		t.Fatalf("clusters route/view = %q\n%s", routed.route, routed.View().Content)
	}
	updated, _ = routed.Update(navigation.NavigateMsg{Route: navigation.Repositories})
	routed = updated.(Model)
	if routed.route != navigation.Repositories || !strings.Contains(routed.View().Content, "Repositories") {
		t.Fatalf("repositories route/view = %q\n%s", routed.route, routed.View().Content)
	}
	updated, _ = routed.Update(navigation.NavigateMsg{Route: navigation.Pipelines})
	routed = updated.(Model)
	if routed.route != navigation.Pipelines || !strings.Contains(routed.View().Content, "Pipelines") {
		t.Fatalf("pipelines route/view = %q\n%s", routed.route, routed.View().Content)
	}
	updated, _ = routed.Update(navigation.NavigateMsg{Route: navigation.AI})
	routed = updated.(Model)
	if routed.route != navigation.AI || !strings.Contains(routed.View().Content, "AI workspaces") {
		t.Fatalf("ai route/view = %q\n%s", routed.route, routed.View().Content)
	}
	updated, _ = routed.Update(navigation.NavigateMsg{Route: navigation.Welcome})
	if got := updated.(Model).route; got != navigation.Welcome {
		t.Fatalf("route = %q", got)
	}
	updated, _ = model.Update(navigation.NavigateMsg{Route: navigation.Up})
	routed = updated.(Model)
	if routed.route != navigation.Up || !strings.Contains(routed.View().Content, "Setup mode") {
		t.Fatalf("up route/view = %q\n%s", routed.route, routed.View().Content)
	}
	updated, _ = model.Update(navigation.NavigateMsg{Route: navigation.Down})
	routed = updated.(Model)
	if routed.route != navigation.Down || !strings.Contains(routed.View().Content, "Destroy mode") {
		t.Fatalf("down route/view = %q\n%s", routed.route, routed.View().Content)
	}
	updated, _ = model.Update(navigation.NavigateMsg{Route: navigation.Edge})
	routed = updated.(Model)
	if routed.route != navigation.Edge || !strings.Contains(routed.View().Content, "Edge commands") {
		t.Fatalf("edge route/view = %q\n%s", routed.route, routed.View().Content)
	}
}

func TestModelRoutesAIDedicatedScreen(t *testing.T) {
	model := New(t.Context(), theme.New(colorprofile.ASCII), Dependencies{})
	updated, _ := model.Update(navigation.NavigateMsg{Route: navigation.AI})
	routed := updated.(Model)
	if routed.route != navigation.AI || !strings.Contains(routed.View().Content, "AI workspaces") {
		t.Fatalf("ai route/view = %q\n%s", routed.route, routed.View().Content)
	}
}

func TestRunRejectsMissingTerminal(t *testing.T) {
	if err := Run(t.Context(), nil, nil, Dependencies{}); !errors.Is(err, ErrNoTerminal) {
		t.Fatalf("Run() error = %v", err)
	}
}

func TestModelLoadsWelcomeSnapshot(t *testing.T) {
	var console welcomebridge.ConsoleConnection
	loader := welcomeLoaderFunc(func(context.Context) (welcomebridge.Snapshot, error) {
		return welcomebridge.Snapshot{
			Version: "v1.0.0",
			App:     welcomebridge.AppProfile{Configured: true, Email: "dev@example.com"},
			Console: console,
		}, nil
	})
	model := New(t.Context(), theme.New(colorprofile.ASCII), Dependencies{Welcome: loader})
	cmd := model.Init()
	if cmd == nil {
		t.Fatal("Init() did not load the welcome snapshot")
	}
	updated := tea.Model(model)
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, batchCmd := range batch {
			updated, _ = updated.Update(batchCmd())
		}
	} else {
		updated, _ = updated.Update(msg)
	}
	loaded := updated.(Model)
	loaded.width = 80
	if got := loaded.View().Content; !strings.Contains(got, "dev@example.com") {
		t.Fatalf("welcome view does not contain loaded identity:\n%s", got)
	}

	updated, _ = loaded.Update(navigation.NavigateMsg{Route: navigation.Access})
	console = welcomebridge.ConsoleConnection{Configured: true, URL: "https://new.example.com"}
	updated, cmd = updated.Update(navigation.NavigateMsg{Route: navigation.Welcome})
	if cmd == nil {
		t.Fatal("returning from Access did not refresh the welcome snapshot")
	}
	updated, _ = updated.Update(cmd())
	if !strings.Contains(updated.View().Content, console.URL) {
		t.Fatal("Welcome did not show the selected Console")
	}
	updated, _ = updated.Update(navigation.NavigateMsg{Route: navigation.Deployments})
	if !strings.Contains(updated.View().Content, console.URL) {
		t.Fatal("Deployments did not show the selected Console")
	}
}
