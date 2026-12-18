package devboxes

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"

	"github.com/pluralsh/plural-cli/pkg/devbox/state"
	"github.com/pluralsh/plural-cli/tui/theme"
)

func deviceModel(t *testing.T, st *state.State) Model {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	m := New(t.Context(), theme.New(colorprofile.ASCII))
	m.Init(80, 24)
	m.device, m.actions = st, actions(st)
	return m
}

func configured() *state.State {
	return &state.State{Mode: state.ModeK3s, Project: &state.Project{Name: "engineering"}, Cluster: &state.Cluster{Handle: "device"}, Runners: []state.Runner{{Name: "catalog", Catalog: true}, {Name: "extra"}}}
}

func press(m Model, key rune) Model {
	k := tea.KeyPressMsg{Code: key}
	if key > 0 && key < 128 {
		k.Text = string(key)
	}
	m, _ = m.Update(k)
	return m
}

func selectCommand(t *testing.T, m Model, cmd string) Model {
	t.Helper()
	for i, a := range m.actions {
		if a.command == cmd {
			m.cursor = i
			return press(m, tea.KeyEnter)
		}
	}
	t.Fatalf("missing command %q", cmd)
	return m
}

func TestSetupReview(t *testing.T) {
	m := selectCommand(t, deviceModel(t, nil), "up --existing-cluster")
	m, _ = m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	if m.mode != form || m.err == nil {
		t.Fatal("an existing cluster needs an explicit target")
	}
	m, _ = m.Update(tea.PasteMsg{Content: "/tmp/config with spaces"})
	m = press(m, tea.KeyEnter)
	m, _ = m.Update(tea.PasteMsg{Content: "dev"})
	m, _ = m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	want := []string{"devbox", "up", "--existing-cluster", "--kubeconfig=/tmp/config with spaces", "--context=dev"}
	if m.mode != review || !slices.Equal(m.current().args(m.values), want) {
		t.Fatal(m.View(80, 24))
	}
	m = press(m, 'e')
	if m.input.Value() != "/tmp/config with spaces" {
		t.Fatal("edit lost value")
	}
	if press(m, tea.KeyEsc).mode != menu {
		t.Fatal("cancel did not return to menu")
	}
}

func TestRunnerActions(t *testing.T) {
	m := deviceModel(t, configured())
	a := selectCommand(t, m, "runner add").current()
	got := a.args(map[string]string{runnerName: "fast", "cpu": "2", "agent": "codex, claude", "image": "test; echo hello"})
	want := []string{"devbox", "runner", "add", "--cpu=2", "--agent=codex", "--agent=claude", "--image=test; echo hello", "fast"}
	if !slices.Equal(got, want) {
		t.Fatal(got)
	}
	m = selectCommand(t, m, "runner remove")
	m.input.SetValue("catalog")
	m = press(m, tea.KeyEnter)
	if m.err == nil || m.mode != form {
		t.Fatal("accepted catalog runner")
	}
	m.input.SetValue("extra")
	m = press(m, tea.KeyEnter)
	if m.mode != review || !strings.Contains(m.View(80, 24), "runner remove extra") {
		t.Fatal(m.View(80, 24))
	}
	if press(m, tea.KeyEnter).mode != review || press(m, tea.KeyEsc).mode != menu {
		t.Fatal("confirmation bypassed")
	}
}

func TestDeviceModes(t *testing.T) {
	st := configured()
	st.Mode = state.ModeExisting
	st.Runners = st.Runners[:1]
	for _, a := range actions(st) {
		switch a.command {
		case "down --purge", "start", "stop", "runner remove", "up --existing-cluster":
			t.Fatal(a.command)
		}
	}
	for _, cmd := range []string{"down", "down --purge", "defaults set --clear", "start", "stop"} {
		m := selectCommand(t, deviceModel(t, configured()), cmd)
		if m.mode != review || press(m, tea.KeyEnter).Busy() {
			t.Fatal(cmd)
		}
		next, run := m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
		if !next.Busy() || run == nil {
			t.Fatal("missing execution command")
		}
	}
}

func TestLayoutsAndScroll(t *testing.T) {
	m := deviceModel(t, configured())
	for _, screen := range []Model{m, selectCommand(t, m, "runner add"), selectCommand(t, m, "down --purge"), selectCommand(t, deviceModel(t, nil), "up --existing-cluster")} {
		for _, w := range []int{80, 120} {
			lines := strings.Split(screen.View(w, 24), "\n")
			if len(lines) != 24 || !strings.Contains(lines[23], "ctrl+g home") {
				t.Fatal(lines)
			}
			for _, line := range lines {
				if lipgloss.Width(line) > w {
					t.Fatal(line)
				}
			}
		}
	}
	m.mode = running
	m, _ = m.Update(finished{output: strings.Repeat("runner\n", 45) + "last"})
	for i := 0; i < 8; i++ {
		m = press(m, tea.KeyPgDown)
	}
	if !strings.Contains(m.View(80, 24), "last") || strings.Contains(press(m, tea.KeyUp).View(80, 24), "last") {
		t.Fatal("scroll stuck at bottom")
	}
}
