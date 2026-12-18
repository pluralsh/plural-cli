package up

import (
	"errors"
	"strings"

	"al.essio.dev/pkg/shellescape"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/go-git/go-git/v5/plumbing"

	pkgup "github.com/pluralsh/plural-cli/pkg/up"
	"github.com/pluralsh/plural-cli/tui/components/page"
)

func (m Model) bootstrapRef() string {
	if m.gitRef == "" {
		return pkgup.DefaultBootstrapBranch
	}
	return m.gitRef
}

func (m Model) cli(ignorePreflights bool) string {
	cmd := m.flow.CLI(ignorePreflights)
	if !m.cloudBYOK() && m.bootstrapRef() != pkgup.DefaultBootstrapBranch {
		cmd += " --git-ref " + shellescape.Quote(m.gitRef)
	}
	return cmd
}

func (m Model) editBootstrapRef() (Model, tea.Cmd) {
	m.refReturn, m.mode = m.mode, modeBootstrapRef
	m.err = nil
	m.formInput.EchoMode = textinput.EchoNormal
	m.formInput.Placeholder = pkgup.DefaultBootstrapBranch
	m.formInput.SetValue(m.gitRef)
	m.formInput.CursorEnd()
	cmd := m.formInput.Focus()
	return m, cmd
}

func (m Model) updateBootstrapRef(action keyAction, key tea.KeyPressMsg) (Model, tea.Cmd) {
	m.err = nil
	switch action {
	case keyActionConfirm:
		ref := strings.TrimSpace(m.formInput.Value())
		if ref != "" && plumbing.NewBranchReferenceName(ref).Validate() != nil {
			m.err = errors.New("invalid branch or tag name (examples: feature/my-change, v1.2.0)")
			return m, nil
		}
		m.gitRef = ref
	case keyActionBack:
		// Leave the saved ref unchanged.
	default:
		var cmd tea.Cmd
		m.formInput, cmd = m.formInput.Update(key)
		return m, cmd
	}
	m.formInput.Blur()
	m.formInput.SetValue("")
	m.formInput.Placeholder = ""
	m.mode = m.refReturn
	return m, nil
}

func (m Model) viewBootstrapRef(width int) (string, string) {
	input := m.formInput
	input.SetWidth(width - 8)
	input.SetCursor(input.Position())
	lines := []string{
		"Choose a branch or tag from pluralsh/bootstrap.",
		m.theme.Muted.Render("Your workspace's Git branch stays the same."),
		"",
		m.theme.Title.Render("Branch or tag (--git-ref)"),
		input.View(),
		"",
		m.theme.Muted.Render("Leave empty to use " + pkgup.DefaultBootstrapBranch + "."),
	}
	if m.err != nil {
		lines = append(lines, "", m.theme.Danger.Render(m.err.Error()))
	}
	return page.Panel(m.theme, "Bootstrap source", lines, width, 13, true), "enter save · esc cancel"
}
