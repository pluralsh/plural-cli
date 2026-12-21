package devboxes

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"al.essio.dev/pkg/shellescape"
	"github.com/charmbracelet/x/ansi"
	"github.com/pluralsh/plural-cli/tui/components/page"
)

func (m Model) View(width, height int) string {
	width, height = page.Size(width, height)
	if width < page.MinimumWidth || height < page.MinimumHeight {
		return page.Unsupported(m.theme, width, height)
	}
	w := page.ContentWidth(width)
	title, lines, help := m.content(w-4, height-7)
	body := page.Panel(m.theme, title, lines, w, height-5, true)
	return page.RenderWithHome(m.theme, width, height, "Devboxes", m.summary(), body, help, !m.Busy())
}

func (m Model) content(w, rows int) (string, []string, string) {
	switch m.mode {
	case form:
		return m.formView(w)
	case review:
		return m.reviewView(w, rows)
	case running:
		title := m.current().title + " · Running…"
		if m.cancelling {
			title = m.current().title + " · Cancelling…"
		}
		if !m.follow {
			title += " · paused scroll"
		}
		lines := m.resultLines(w)
		if m.output == "" {
			lines = []string{"Starting plural devbox " + m.current().command + "…"}
		}
		start := min(m.offset, max(0, len(lines)-rows))
		if m.follow {
			start = max(0, len(lines)-rows)
		}
		return title, lines[start:min(len(lines), start+rows)], "pgup/pgdn scroll · end follow · ctrl+c cancel"
	case result:
		title := "Command finished"
		if m.err != nil {
			title = "Command failed"
			if errors.Is(m.err, context.Canceled) {
				title = "Command cancelled"
			}
		}
		lines := m.resultLines(w)
		start := min(m.offset, max(0, len(lines)-rows))
		if len(lines) > rows {
			title += fmt.Sprintf(" · %d–%d / %d", start+1, start+rows, len(lines))
		}
		return title, lines[start:min(len(lines), start+rows)], "↑/↓ scroll · pgup/pgdn · esc back"
	default:
		return m.menuView()
	}
}

func (m Model) resultLines(w int) []string {
	out := m.output
	if m.err != nil {
		out = strings.TrimSpace(out + "\n\n" + m.err.Error())
	}
	if out == "" {
		out = "No output."
	}
	return strings.Split(ansi.Hardwrap(out, w, true), "\n")
}

func (m Model) menuView() (string, []string, string) {
	if m.err != nil {
		return "Device unavailable", []string{m.theme.Danger.Render(m.err.Error())}, "r refresh · esc back"
	}
	var lines []string
	if m.device == nil {
		lines = []string{m.theme.Title.Render("Connect this machine to Plural Console"),
			"Choose a project prepared with the devbox-device catalog entry.",
			m.theme.Muted.Render("Use local k3s on Linux or bring an existing Kubernetes cluster."), ""}
	} else {
		lines = []string{m.theme.Title.Render("Device") + "  " + m.device.ConsoleURL}
		if m.pinnedContext != "" {
			lines = append(lines, m.theme.Muted.Render("Context  "+m.pinnedContext))
		}
		if len(m.device.Runners) > 0 {
			var names []string
			for _, r := range m.device.Runners {
				names = append(names, r.Name)
			}
			lines = append(lines, m.theme.Muted.Render("Runners  "+strings.Join(names, ", ")))
		}
		lines = append(lines, "")
	}
	for i, a := range m.actions {
		label := fmt.Sprintf("%-28s  ", a.title)
		line := "  " + label + m.theme.Muted.Render("devbox "+a.command)
		if i == m.cursor {
			line = m.theme.Title.Render("› "+label) + "devbox " + a.command
		}
		lines = append(lines, line)
	}
	lines = append(lines, "", m.theme.Muted.Render(m.current().description))
	title := "Device & runners"
	if m.defaults {
		title = "Project defaults"
	}
	return title, lines, "↑/↓ select · enter open · r refresh · esc back"
}

func (m Model) formView(w int) (string, []string, string) {
	a := m.current()
	lines := []string{a.description, ""}
	if a.command == "up" && m.pinnedContext != "" {
		lines = append(lines, fmt.Sprintf("%-22s  %s", "context (saved)", m.pinnedContext))
	}
	if a.command == "runner remove" {
		var names []string
		for _, r := range m.device.Runners {
			if !r.Catalog {
				names = append(names, r.Name)
			}
		}
		lines[0] = "Removable runners   " + strings.Join(names, ", ")
	}
	input := m.input
	input.SetWidth(w - 26)
	for i, key := range a.fields {
		label := fmt.Sprintf("%-22s", key)
		value := m.values[key]
		if i == m.field {
			lines = append(lines, m.theme.Title.Render(label)+input.View())
			continue
		}
		if value == "" {
			value = m.theme.Muted.Render(hints[key])
		}
		lines = append(lines, label+"  "+value)
	}
	if m.err != nil {
		lines = append(lines, "", m.theme.Danger.Render(m.err.Error()))
	} else {
		lines = append(lines, "", m.theme.Muted.Render("Blank fields keep CLI defaults. Ctrl+R reviews your choices."))
	}
	return fmt.Sprintf("%s · %d/%d", a.title, m.field+1, len(a.fields)), lines, "↑/↓ fields · ctrl+r review · esc back"
}

func (m Model) reviewView(w, rows int) (string, []string, string) {
	a := m.current()
	desc := m.theme.Body.Render(a.description)
	if strings.HasPrefix(a.command, "down") || a.command == "runner remove" || a.command == "defaults set --clear" {
		desc = m.theme.Danger.Render(a.description)
	}
	args := a.args(m.values)
	for i, arg := range args {
		args[i] = shellescape.Quote(arg)
	}
	lines := []string{desc, ""}
	if m.pinnedContext != "" {
		lines = append(lines, "Saved context  "+m.pinnedContext, "")
	}
	lines = append(lines, m.theme.Title.Render("Command"))
	lines = append(lines, strings.Split(ansi.Hardwrap("plural "+strings.Join(args, " "), w, true), "\n")...)
	if len(lines) > rows-4 {
		lines = append(lines[:rows-5], m.theme.Muted.Render("…"))
	}
	lines = append(lines, "", "Progress and prompts will appear here.", "", m.theme.Title.Render("Press y to continue."))
	help := "y run · esc cancel"
	if len(a.fields) > 0 {
		help = "y run · e edit · esc cancel"
	}
	return "Review · " + a.title, lines, help
}
