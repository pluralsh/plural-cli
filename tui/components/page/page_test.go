package page

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"

	"github.com/pluralsh/plural-cli/tui/theme"
)

func TestRenderAnchorsSharedChromeAndHelp(t *testing.T) {
	theme := theme.New(colorprofile.ASCII)
	body := Panel(theme, "Content", []string{"one", "two"}, ContentWidth(80), 6, true)
	view := ansi.Strip(Render(theme, 80, 24, "Screen", "✓ ready", body, "esc back"))
	lines := strings.Split(view, "\n")
	if len(lines) != 24 {
		t.Fatalf("height = %d, want 24", len(lines))
	}
	if !strings.HasPrefix(lines[0], "  Plural  Screen") || !strings.Contains(lines[len(lines)-1], "esc back") {
		t.Fatalf("shared chrome is incomplete:\n%s", view)
	}
	for _, line := range lines {
		if got := lipgloss.Width(line); got > 80 {
			t.Fatalf("line width %d exceeds 80: %q", got, line)
		}
	}
}

func TestKeyHelpKeepsNavigationVisible(t *testing.T) {
	width := ContentWidth(MinimumWidth)
	longHelp := strings.Repeat("r refresh · ", 10) + "esc back · ctrl+c quit"
	got := keyHelp(longHelp, width, true)
	if lipgloss.Width(got) > width || strings.Count(got, "ctrl+c") != 1 ||
		!strings.HasSuffix(got, "esc back · ctrl+g home · ctrl+c quit") {
		t.Fatalf("navigation lost or duplicated: %q", got)
	}
	if got := keyHelp("esc cancel · ctrl+c cancel", width, true); got != "esc cancel · ctrl+g home · ctrl+c cancel" {
		t.Fatalf("wrong cancel binding: %q", got)
	}
	if got := keyHelp("", width, false); got != "ctrl+g locked · ctrl+c quit" {
		t.Fatalf("unexpected help when navigation is locked: %q", got)
	}
}

func TestUnsupportedUsesWelcomeMinimum(t *testing.T) {
	view := ansi.Strip(Render(theme.New(colorprofile.ASCII), 79, 23, "Screen", "", "", ""))
	if !strings.Contains(view, "79×23") || !strings.Contains(view, "80×24") {
		t.Fatalf("unsupported dimensions missing:\n%s", view)
	}
}
