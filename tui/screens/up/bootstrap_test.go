package up

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	upbridge "github.com/pluralsh/plural-cli/pkg/bridge/up"
)

func TestBootstrapRefFromSetupReachesGeneration(t *testing.T) {
	const branch = "feature/pin-aks-module"
	for _, shortcut := range "scdx" {
		t.Run(string(shortcut), func(t *testing.T) {
			m := testModel(t)
			if m.runInput().Generate.GitRef != "main" || strings.Contains(m.cli(false), "--git-ref") {
				t.Fatal("expected the default bootstrap source")
			}
			m = startupKey(t, m, 'b')
			if m.mode != modeBootstrapRef || !strings.Contains(m.View(80, 24), "--git-ref") {
				t.Fatal("missing bootstrap source editor")
			}
			m, _ = m.Update(tea.PasteMsg{Content: branch})
			m = startupKey(t, m, tea.KeyEnter)
			if m.mode != modeSelectFlow || !strings.Contains(m.View(80, 24), branch) {
				t.Fatalf("unexpected setup after editing: %s", m.View(80, 24))
			}
			m = chooseMode(t, m, shortcut)
			m.provider = upbridge.Provider{ID: "azure", Title: "Azure"}
			m.alreadyInit = true
			m, _ = m.beginPlan()
			want := m.flow.CLI(m.ignorePreflights) + " --git-ref " + branch
			if !strings.Contains(m.View(120, 30), want) {
				t.Fatalf("missing CLI preview %q", want)
			}
			m = startupKey(t, m, tea.KeyEnter)
			if !strings.Contains(m.View(80, 24), branch) {
				t.Fatal("generation did not identify the selected source")
			}
			m = drainRun(t, m, nil)
			calls := m.runner.(*stubRunner).calls
			if len(calls) != 1 || calls[0].Generate.GitRef != branch || !calls[0].SkipFlush {
				t.Fatalf("wrong bootstrap input: %+v", calls)
			}
		})
	}
}

func TestBootstrapRefPlanEditAndCancel(t *testing.T) {
	m := testModel(t)
	m.mode, m.flow, m.gitRef = modeSelected, m.flows[0], "release/v1"
	m.formValues = map[string]string{"cluster": "demo"}
	m = startupKey(t, m, 'b')
	m.formInput.SetValue("bad..ref")
	m = startupKey(t, m, tea.KeyEnter)
	if m.mode != modeBootstrapRef || m.err == nil || m.gitRef != "release/v1" {
		t.Fatal("invalid input should not change the saved ref")
	}
	m = startupKey(t, m, tea.KeyEsc)
	if m.mode != modeSelected || m.err != nil || m.gitRef != "release/v1" || m.formValues["cluster"] != "demo" {
		t.Fatal("cancel should preserve the plan")
	}
	m = startupKey(t, m, 'b')
	m.formInput.SetValue(" v1.2.3 ")
	m = startupKey(t, m, tea.KeyEnter)
	if m.mode != modeSelected || m.runInput().Generate.GitRef != "v1.2.3" {
		t.Fatal("tag did not reach the generation input")
	}
	m = startupKey(t, m, 'b')
	m.formInput.SetValue("")
	m = startupKey(t, m, tea.KeyEnter)
	if m.bootstrapRef() != "main" || m.cli(false) != "plural up" {
		t.Fatal("an empty ref should restore main")
	}
}

func TestBootstrapRefPreviewAndLayout(t *testing.T) {
	m := testModel(t)
	m.gitRef = "feature/$USER"
	if got := m.cli(true); got != "plural up --ignore-preflights --git-ref 'feature/$USER'" {
		t.Fatalf("unsafe command preview: %q", got)
	}
	m.gitRef = strings.Repeat("long-branch/", 12) + "change"
	for _, screen := range []mode{modeSelectFlow, modeBootstrapRef, modeSelected} {
		m.mode = screen
		m.formInput.SetValue(m.gitRef)
		lines := strings.Split(normalizeView(m.View(80, 24)), "\n")
		if len(lines) != 24 || !strings.Contains(lines[23], "ctrl+g home") {
			t.Fatalf("missing navigation on screen %d", screen)
		}
		for _, line := range lines {
			if lipgloss.Width(line) > 80 {
				t.Fatalf("line exceeds screen width: %q", line)
			}
		}
	}
}

func TestCloudBYOKSkipsBootstrapRef(t *testing.T) {
	m := testModel(t)
	m.mode, m.flow, m.gitRef = modeSelected, m.flows[1], "feature/other"
	m.provider = upbridge.Provider{ID: "byok"}
	m = startupKey(t, m, 'b')
	if m.mode != modeSelected || m.runInput().Generate.GitRef != "" ||
		strings.Contains(m.View(120, 30), "feature/other") || strings.Contains(m.cli(false), "--git-ref") {
		t.Fatal("Cloud BYOK should not use or offer a bootstrap source")
	}
}
