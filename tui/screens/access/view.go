package access

import (
	"fmt"

	"charm.land/lipgloss/v2"

	"github.com/pluralsh/plural-cli/tui/components/page"
)

const profilePanelHeight = 8
const profilesPerPanel = (profilePanelHeight - 2) / 2

func (m Model) View(width, height int) string {
	width, height = page.Size(width, height)
	if width < page.MinimumWidth || height < page.MinimumHeight {
		return page.Unsupported(m.theme, width, height)
	}
	contentWidth := page.ContentWidth(width)
	status := m.headerStatus()

	var body, help string
	switch m.mode {
	case modeDeviceLogin:
		body = page.Panel(m.theme, "Plural App device login", m.deviceLoginLines(), contentWidth, 9, true)
		help = "esc cancel · ctrl+c cancel"
	case modeConsoleForm:
		body = page.Panel(m.theme, "Add Console connection", m.consoleFormLines(contentWidth-4), contentWidth, 9, true)
		help = "enter next/save · esc cancel"
	case modeAccounts:
		body, help = m.accountPickerView(contentWidth, height)
	default:
		body = m.profileOverview(contentWidth)
		switch {
		case m.HasCancellableOperation():
			help = "esc cancel · ctrl+c cancel"
		case contentWidth < 112:
			help = "tab · ↑/↓ · enter · n/c add · i act · esc back"
		default:
			help = "tab panel · ↑/↓ · enter use · n App · c Console · i act as · x stop · r · esc back"
		}
	}
	return page.Render(m.theme, width, height, "Identity & connections", status, body, help)
}

func (m Model) headerStatus() string {
	if m.loading {
		return m.theme.Warning.Render("◌ working")
	}
	if m.err != nil {
		return m.theme.Danger.Render("✗ attention required")
	}
	if m.snapshot.Context.Base == nil && m.snapshot.Context.Console == nil {
		return m.theme.Warning.Render("○ setup available")
	}
	return m.theme.Success.Render("✓ context ready")
}

func (m Model) profileOverview(width int) string {
	gap := 1
	leftWidth := (width - gap) / 2
	rightWidth := width - gap - leftWidth
	appTitle := profileTitle("Plural App profiles", m.appCursor, len(m.snapshot.State.Profiles))
	consoleTitle := profileTitle("Console profiles", m.consoleCursor, len(m.snapshot.State.ConsoleProfiles))
	profiles := page.Panel(m.theme, appTitle, m.profileLines(), leftWidth, profilePanelHeight, m.panel == 0)
	consoles := page.Panel(m.theme, consoleTitle, m.consoleLines(), rightWidth, profilePanelHeight, m.panel == 1)
	columns := lipgloss.JoinHorizontal(lipgloss.Top, profiles, " ", consoles)
	return columns + "\n\n" + page.Panel(m.theme, "Effective context", m.contextLines(), width, 6, false)
}

func profileTitle(title string, cursor, count int) string {
	if count > profilesPerPanel {
		return fmt.Sprintf("%s · %d/%d", title, cursor+1, count)
	}
	return title
}

func (m Model) profileLines() []string {
	if len(m.snapshot.State.Profiles) == 0 {
		return []string{m.theme.Warning.Render("○ Not connected"), m.theme.Muted.Render("  Press n to sign in with a device code.")}
	}
	start, end := page.Window(m.appCursor, len(m.snapshot.State.Profiles), profilesPerPanel)
	lines := make([]string, 0, 2*(end-start))
	for i := start; i < end; i++ {
		profile := m.snapshot.State.Profiles[i]
		cursor := "  "
		if m.panel == 0 && i == m.appCursor {
			cursor = "› "
		}
		active := ""
		if profile.ID == m.snapshot.State.ActiveProfileID {
			active = "  " + m.theme.Success.Render("ACTIVE")
		}
		lines = append(lines, cursor+profile.Name+active, "    "+m.theme.Muted.Render(profile.Email))
	}
	return lines
}

func (m Model) consoleLines() []string {
	if len(m.snapshot.State.ConsoleProfiles) == 0 {
		return []string{m.theme.Warning.Render("○ Skipped for now"), m.theme.Muted.Render("  Press c to connect later.")}
	}
	start, end := page.Window(m.consoleCursor, len(m.snapshot.State.ConsoleProfiles), profilesPerPanel)
	lines := make([]string, 0, 2*(end-start))
	for i := start; i < end; i++ {
		profile := m.snapshot.State.ConsoleProfiles[i]
		cursor := "  "
		if m.panel == 1 && i == m.consoleCursor {
			cursor = "› "
		}
		active := ""
		if profile.ID == m.snapshot.State.ActiveConsoleID {
			active = "  " + m.theme.Success.Render("ACTIVE")
		}
		lines = append(lines, cursor+profile.Name+active, "    "+m.theme.Muted.Render(profile.URL))
	}
	return lines
}

func (m Model) contextLines() []string {
	base, acting, console := "not connected", "self", "not connected"
	if m.snapshot.Context.Base != nil {
		base = m.snapshot.Context.Base.Email + " via " + m.snapshot.Context.Base.Name
	}
	if m.snapshot.Context.Acting != nil {
		acting = m.theme.Warning.Render(m.snapshot.Context.Acting.Email) + m.theme.Muted.Render(" · session only")
	}
	if m.snapshot.Context.Console != nil {
		console = m.snapshot.Context.Console.Name + " · " + m.snapshot.Context.Console.URL
	}
	lines := []string{"Base account  " + base, "Acting as     " + acting, "Console       " + console}
	if m.err != nil {
		lines = append(lines, m.theme.Danger.Render("Error         "+m.err.Error()))
	}
	return lines
}

func accountPageSize(height int) int {
	_, height = page.Size(0, height)
	// Reserve five rows for the page header and help, two for the border,
	// and two for the session notice below the accounts.
	return max(1, height-9)
}

func (m Model) accountPickerView(width, height int) (string, string) {
	const heading = "Choose acting identity"
	accounts := m.snapshot.ServiceAccounts
	if len(accounts) == 0 {
		lines := []string{m.theme.Warning.Render("○ No service accounts available.")}
		return page.Panel(m.theme, heading, lines, width, 6, true), "esc back"
	}
	start, end := page.Window(m.accountCursor, len(accounts), accountPageSize(height))
	lines := make([]string, 0, end-start+2)
	for i := start; i < end; i++ {
		if i == m.accountCursor {
			lines = append(lines, m.theme.Title.Render("› "+accounts[i].Email))
		} else {
			lines = append(lines, "  "+accounts[i].Email)
		}
	}
	lines = append(lines, "", m.theme.Muted.Render("The selected identity applies only to this session."))
	title := fmt.Sprintf("%s · %d of %d", heading, m.accountCursor+1, len(accounts))
	help := "↑/↓ or wheel · PgUp/PgDn · Home/End · enter use · esc cancel"
	if width < 90 {
		help = "↑/↓ · PgUp/PgDn · Home/End · enter · esc cancel"
	}
	return page.Panel(m.theme, title, lines, width, max(10, len(lines)+2), true), help
}

func (m Model) consoleFormLines(innerWidth int) []string {
	labels := []string{"Name", "URL", "Token"}
	lines := make([]string, 0, 4+len(m.form))
	lines = append(lines, m.theme.Muted.Render("Console is optional; press esc to finish setup without it."), "")
	for i, input := range m.form {
		marker := "  "
		if i == m.formIndex {
			marker = "› "
		}
		prefix := fmt.Sprintf("%s%-7s ", marker, labels[i])
		input.SetWidth(innerWidth - lipgloss.Width(prefix+input.Prompt) - 1)
		input.SetCursor(input.Position())
		lines = append(lines, prefix+input.View())
	}
	return append(lines, "", m.theme.Muted.Render("Your token is stored securely."))
}

func (m Model) deviceLoginLines() []string {
	return []string{m.theme.Muted.Render("Open this URL in your browser:"), m.theme.Link.Render(m.authorization.LoginURL), "", m.theme.Warning.Render("◌ Waiting for authorization…"), "", m.theme.Muted.Render("Console can be skipped and connected later from this screen.")}
}
