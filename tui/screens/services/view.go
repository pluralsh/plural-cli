package services

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/pluralsh/plural-cli/tui/components/page"
)

func (m Model) View(width, height int) string {
	width, height = page.Size(width, height)
	if width < page.MinimumWidth || height < page.MinimumHeight {
		return page.Unsupported(m.theme, width, height)
	}
	contentWidth := page.ContentWidth(width)
	status := m.headerStatus()
	body, help := m.bodyAndHelp(contentWidth, height)
	title := "Services"
	switch m.mode {
	case modeReview, modeOperating, modeResult:
		title = m.pending.title
		if title == "" {
			title = "Services"
		}
	case modeDeleteConfirm:
		title = "Delete · " + m.detail.Name
	case modeTarball:
		title = "Download tarball · " + m.detail.Name
	case modeCreate:
		title = "Create service · " + clusterLabel(m.cluster)
	case modeEdit:
		title = "Edit · " + m.detail.Name
	case modeClone:
		title = "Clone · " + m.detail.Name
	case modeCloneCluster:
		title = "Clone · choose destination"
	case modeWorkbench:
		title = "Workbench · " + m.detail.Name
	case modeDetail:
		title = "Services · " + m.detail.Name
	}
	return page.RenderWithHome(m.theme, width, height, title, status, body, help, m.CanGoHome())
}

func (m Model) headerStatus() string {
	if m.loading || m.mode == modeOperating {
		return m.theme.Warning.Render("◌ working")
	}
	if m.needsAuth {
		return m.theme.Warning.Render("○ connect Console")
	}
	if m.err != nil && m.mode != modeResult {
		return m.theme.Danger.Render("✗ attention")
	}
	switch m.mode {
	case modeReview:
		if m.pending.danger {
			return m.theme.Danger.Render("destructive")
		}
		return m.theme.Warning.Render("review")
	case modeResult:
		if m.result == "ok" || (m.result != "failed" && m.result != "") {
			if m.pending.kind == actionTarball && m.result != "ok" {
				return m.theme.Success.Render("saved")
			}
			if m.result == "failed" {
				return m.theme.Danger.Render("failed")
			}
			return m.theme.Success.Render("done")
		}
		return m.theme.Danger.Render("failed")
	case modeDetail:
		return m.statusBadge(m.detail.Status)
	case modeList:
		if m.serviceFilter != "" {
			return m.theme.Muted.Render(fmt.Sprintf("%d matching · %s", len(m.page.Items), clusterLabel(m.cluster)))
		}
		return m.theme.Success.Render(fmt.Sprintf("%d services · %s", len(m.page.Items), clusterLabel(m.cluster)))
	case modeClusters:
		if m.clusterFilter != "" {
			return m.theme.Muted.Render(fmt.Sprintf("%d matching clusters", len(m.clusters)))
		}
		return m.theme.Success.Render(fmt.Sprintf("%d clusters", len(m.clusters)))
	case modeWorkbench:
		return m.theme.Muted.Render("dry-run only")
	default:
		return m.theme.Muted.Render("services")
	}
}

func (m Model) bodyAndHelp(width, height int) (string, string) {
	if m.mode == modeFilter {
		title := "Filter services"
		hint := "Filter by name, namespace, status, or git path."
		if m.filteringCluster {
			title = "Filter clusters"
			hint = "Filter by handle, name, or id."
		}
		lines := []string{m.theme.Muted.Render(hint), "", m.filterInput.View()}
		return page.Panel(m.theme, title, lines, width, 6, true), "enter apply · esc cancel"
	}
	if m.needsAuth {
		lines := []string{
			m.theme.Warning.Render("○ Console is not connected"),
			m.theme.Muted.Render("  Connect a Console profile to browse services."),
			"",
			m.theme.Body.Render("Press c to open Access."),
		}
		return page.Panel(m.theme, "Console required", lines, width, 8, true), "c connect · esc back · ctrl+c quit"
	}
	switch m.mode {
	case modeReview:
		lines := append([]string{}, m.pending.lines...)
		lines = append(lines, "", m.theme.Muted.Render("Equivalent CLI"), "  "+m.pending.cli)
		return page.Panel(m.theme, "Plan (immutable)", lines, width, 12, true), "enter confirm · esc back"
	case modeOperating:
		lines := make([]string, 0, 2+len(m.opLog))
		lines = append(lines, m.theme.Warning.Render("● Running…"), "")
		lines = append(lines, m.opLog...)
		return page.Panel(m.theme, "Operation", lines, width, 10, true), "ctrl+c quit"
	case modeResult:
		head := m.theme.Success.Render("✓ Success")
		help := "enter detail · esc back"
		switch {
		case m.result == "failed":
			head = m.theme.Danger.Render("✗ Failed")
			help = "enter retry review · esc detail"
		case m.pending.kind == actionDelete:
			help = "enter list · esc list"
		case m.pending.kind == actionTarball:
			head = m.theme.Success.Render("✓ Wrote " + m.result)
		case m.pending.kind == actionWorkbench:
			head = m.theme.Muted.Render("CLI equivalent")
			help = "esc detail"
		}
		lines := make([]string, 0, 2+len(m.opLog))
		lines = append(lines, head, "")
		lines = append(lines, m.opLog...)
		return page.Panel(m.theme, "Result", lines, width, 12, true), help
	case modeDeleteConfirm:
		lines := []string{
			m.theme.Danger.Render("This permanently deletes the Console service record."),
			m.theme.Muted.Render("Cluster workloads are not automatically uninstalled."),
			"",
			"Service    " + m.detail.Name + " · " + clusterLabel(m.cluster),
			"Type the service name to confirm:",
			"",
			m.formInput.View(),
		}
		if m.err != nil {
			lines = append(lines, "", m.theme.Danger.Render(m.err.Error()))
		}
		return page.Panel(m.theme, "Confirm deletion", lines, width, 11, true), "enter continue · esc cancel"
	case modeTarball:
		lines := []string{
			"Directory  " + m.formInput.View(),
			"",
			m.theme.Muted.Render("Fetches deploy token + tarball and unpacks into that directory."),
		}
		return page.Panel(m.theme, "Destination", lines, width, 7, true), "enter review · esc cancel"
	case modeCreate, modeEdit, modeClone:
		return m.formView(width)
	case modeCloneCluster:
		help := "↑/↓ select · enter use cluster · / filter · r refresh · esc detail"
		if width < 100 {
			help = "↑/↓ · enter · / filter · esc detail"
		}
		return page.Panel(m.theme, m.cloneClusterTitle(), m.clusterLines(width), width, 14, true), help
	case modeWorkbench:
		mode := "› Template (.liquid / .tpl)     Lua engine"
		if !m.wbTemplate {
			mode = "  Template (.liquid / .tpl)   › Lua engine"
		}
		lines := []string{
			mode,
			"",
			"File       " + m.formInput.View(),
			"Context    service " + m.detail.Name + " " + clusterLabel(m.cluster),
			"",
			m.theme.Muted.Render("Enter shows the CLI equivalent. Full in-TUI render lands next."),
		}
		return page.Panel(m.theme, "Workbench", lines, width, 10, true), "tab mode · enter · esc detail"
	case modeDetail:
		actionsH := 8
		summaryH := max(9, height-actionsH-6)
		lines := m.detailLines()
		inner := max(1, summaryH-2)
		offset := m.detailOffset
		if maxOff := max(0, len(lines)-inner); offset > maxOff {
			offset = maxOff
		}
		if offset < 0 {
			offset = 0
		}
		if offset > 0 {
			lines = lines[offset:]
		}
		summary := page.Panel(m.theme, "Describe", lines, width, summaryH, false)
		actions := page.Panel(m.theme, "Actions", m.actionLines(width), width, actionsH, true)
		help := "↑/↓ actions · enter · k e c t m d · pgup/pgdn describe · r refresh · esc list"
		if width < 100 {
			help = "↑/↓ · enter · k e c t m d · pgup/pgdn · r · esc"
		}
		return summary + "\n\n" + actions, help
	case modeClusters:
		help := "↑/↓ · j/k select · enter open cluster · / filter · r refresh · esc back"
		if width < 100 {
			help = "↑/↓ · enter · / filter · esc back"
		}
		return page.Panel(m.theme, m.clusterTitle(), m.clusterLines(width), width, 14, true), help
	default:
		help := "↑/↓ · j/k · enter detail · a create · / filter · n/p page · r refresh · esc"
		if width < 100 {
			help = "↑/↓ · enter · a create · n/p page · esc"
		}
		return page.Panel(m.theme, m.listTitle(), m.listLines(width), width, 14, true), help
	}
}

func (m Model) formView(width int) (string, string) {
	lines := make([]string, 0, len(m.formFields)+4)
	if m.mode == modeClone {
		lines = append(lines,
			m.theme.Muted.Render("Destination  "+clusterLabel(m.cloneDest)),
			m.theme.Muted.Render("Source       "+m.detail.Name+" · "+clusterLabel(m.cluster)),
			"",
		)
	}
	for i, field := range m.formFields {
		value := m.formValues[field.key]
		cursor := "  "
		if i == m.formIndex {
			cursor = "› "
			value = m.formInput.View()
		}
		lines = append(lines, cursor+pad(field.label, 12)+" "+value)
	}
	if m.mode != modeClone {
		lines = append(lines, "", fmt.Sprintf("Dry-run attribute  %v  (ctrl+d toggle)", m.formDryRun))
	}
	step := fmt.Sprintf("field %d/%d", m.formIndex+1, len(m.formFields))
	help := "↑/↓ fields · enter next/review · esc back · " + step
	return page.Panel(m.theme, "Form", lines, width, 12, true), help
}

func (m Model) cloneClusterTitle() string {
	if m.clusterFilter != "" {
		return "Destination clusters · filter “" + m.clusterFilter + "”"
	}
	return "Choose destination cluster"
}

func (m Model) actionLines(width int) []string {
	lines := make([]string, 0, len(detailActions()))
	for i, a := range detailActions() {
		cursor := "  "
		if i == m.actionCursor {
			cursor = "› "
		}
		label := fmt.Sprintf("%s  %-10s  %s", a.shortcut, a.title, a.blurb)
		if a.danger {
			label += "  [destructive]"
			if i == m.actionCursor {
				lines = append(lines, cursor+m.theme.Danger.Render(label))
			} else {
				lines = append(lines, cursor+m.theme.Muted.Render(label))
			}
			continue
		}
		if i == m.actionCursor {
			lines = append(lines, cursor+m.theme.Title.Render(label))
		} else {
			lines = append(lines, cursor+m.theme.Body.Render(label))
		}
		_ = width
	}
	return lines
}

func (m Model) clusterTitle() string {
	if m.clusterFilter != "" {
		return "Clusters · filter “" + m.clusterFilter + "”"
	}
	return "Choose a cluster"
}

func (m Model) listTitle() string {
	title := "Services · " + clusterLabel(m.cluster)
	if m.serviceFilter != "" {
		title += " · filter “" + m.serviceFilter + "”"
	}
	return title
}

func (m Model) clusterLines(width int) []string {
	if m.loading && len(m.clusters) == 0 {
		return []string{m.theme.Warning.Render("◌ Loading clusters…")}
	}
	if m.err != nil {
		return []string{m.theme.Danger.Render("✗ Unable to load clusters"), m.theme.Danger.Render("Error  " + m.err.Error()), m.theme.Muted.Render("Press r to retry.")}
	}
	if len(m.clusters) == 0 {
		return []string{m.theme.Warning.Render("○ No clusters found"), m.theme.Muted.Render("  Adjust the filter or connect another Console.")}
	}
	handleWidth := max(12, min(24, width/3))
	lines := []string{m.theme.Muted.Render("  " + pad("HANDLE", handleWidth) + " " + pad("NAME", 24) + " ID")}
	start, end := visibleWindow(m.clusterCursor, len(m.clusters), 8)
	for i := start; i < end; i++ {
		cluster := m.clusters[i]
		cursor := "  "
		if i == m.clusterCursor {
			cursor = "› "
		}
		handle := cluster.Handle
		if handle == "" {
			handle = "—"
		} else {
			handle = "@" + handle
		}
		row := cursor + pad(handle, handleWidth) + " " + pad(cluster.Name, 24) + " " + cluster.ID
		if m.mode == modeCloneCluster && cluster.ID != "" && cluster.ID == m.detail.ClusterID {
			row += "  " + m.theme.Muted.Render("(source)")
		}
		lines = append(lines, ansi.Truncate(row, width-2, "…"))
	}
	if start > 0 || end < len(m.clusters) {
		lines = append(lines, m.theme.Muted.Render(fmt.Sprintf("  … %d–%d of %d", start+1, end, len(m.clusters))))
	}
	return lines
}

func (m Model) listLines(width int) []string {
	if m.loading && len(m.page.Items) == 0 {
		return []string{m.theme.Warning.Render("◌ Loading services for " + clusterLabel(m.cluster) + "…")}
	}
	if m.err != nil {
		return []string{m.theme.Danger.Render("✗ Unable to load services"), m.theme.Danger.Render("Error  " + m.err.Error()), m.theme.Muted.Render("Press r to retry.")}
	}
	if len(m.page.Items) == 0 {
		return []string{m.theme.Warning.Render("○ No services found"), m.theme.Muted.Render("  Press a to create, or adjust the filter.")}
	}
	nameWidth := max(12, min(28, width/3))
	lines := []string{m.theme.Muted.Render("  " + pad("NAME", nameWidth) + " " + pad("NAMESPACE", 14) + " " + pad("STATUS", 10) + " GIT")}
	start, end := visibleWindow(m.cursor, len(m.page.Items), 8)
	for i := start; i < end; i++ {
		item := m.page.Items[i]
		cursor := "  "
		if i == m.cursor {
			cursor = "› "
		}
		git := strings.TrimSpace(item.GitRef + " " + item.GitFolder)
		if git == "" {
			git = "—"
		}
		row := cursor + pad(item.Name, nameWidth) + " " + pad(item.Namespace, 14) + " " + pad(item.Status, 10) + " " + git
		lines = append(lines, ansi.Truncate(row, width-2, "…"))
	}
	if start > 0 || end < len(m.page.Items) {
		lines = append(lines, m.theme.Muted.Render(fmt.Sprintf("  … %d–%d of %d", start+1, end, len(m.page.Items))))
	}
	if m.page.HasNext || len(m.prevCursors) > 0 {
		pager := "page"
		if len(m.prevCursors) > 0 {
			pager += " · p prev"
		}
		if m.page.HasNext {
			pager += " · n next"
		}
		lines = append(lines, "", m.theme.Muted.Render(pager))
	}
	return lines
}

func visibleWindow(cursor, count, size int) (start, end int) {
	if count <= 0 {
		return 0, 0
	}
	if size <= 0 {
		size = count
	}
	if count <= size {
		return 0, count
	}
	start = cursor - size/2
	if start < 0 {
		start = 0
	}
	end = start + size
	if end > count {
		end = count
		start = end - size
	}
	return start, end
}

func (m Model) detailLines() []string {
	if m.loading {
		return []string{m.theme.Warning.Render("◌ Loading service detail…")}
	}
	if m.err != nil {
		return []string{m.theme.Danger.Render("✗ Unable to load service"), m.theme.Danger.Render(m.err.Error())}
	}
	d := m.detail
	status := m.statusBadge(d.Status)
	if d.DeletedAt != "" {
		status = m.theme.Danger.Render("Terminating") + m.theme.Muted.Render(" · "+d.DeletedAt)
	}
	tarball := d.Tarball
	if tarball == "" {
		tarball = "<none>"
	}
	lines := []string{
		m.labelValue("Id", none(d.ID)),
		m.labelValue("Name", none(d.Name)),
		m.labelValue("Namespace", none(d.Namespace)),
		m.labelValue("Version", none(d.Version)),
		m.labelValue("Status", status),
		m.labelValue("Cluster", m.detailCluster()),
		m.labelValue("Dry run", fmt.Sprintf("%v", d.DryRun)),
		m.labelValue("Templated", fmt.Sprintf("%v", d.Templated)),
		m.labelValue("Tarball", tarball),
	}
	lines = append(lines, m.detailGitLines()...)
	if d.KustomizePath != "" {
		lines = append(lines, m.labelValue("Kustomize", d.KustomizePath))
	}
	lines = append(lines, m.detailRepoLines()...)
	lines = append(lines, m.detailConfigLines()...)
	lines = append(lines, m.detailComponentLines()...)
	lines = append(lines, m.detailErrorLines()...)
	return lines
}

func (m Model) detailCluster() string {
	cluster := m.detail.ClusterName
	if m.detail.ClusterHandle != "" {
		cluster = "@" + m.detail.ClusterHandle
		if m.detail.ClusterName != "" && m.detail.ClusterName != m.detail.ClusterHandle {
			cluster += " · " + m.detail.ClusterName
		}
	}
	if cluster == "" {
		cluster = clusterLabel(m.cluster)
	}
	return none(cluster)
}

func (m Model) detailGitLines() []string {
	d := m.detail
	git := strings.TrimSpace(d.GitRef + " / " + d.GitFolder)
	if git == " / " || git == "" {
		git = "—"
	}
	lines := []string{m.labelValue("Git", git)}
	if d.GitRef != "" || d.GitFolder != "" {
		if d.GitRef != "" {
			lines = append(lines, m.indentValue("Ref", d.GitRef))
		}
		if d.GitFolder != "" {
			lines = append(lines, m.indentValue("Folder", d.GitFolder))
		}
	}
	revision := d.RevisionID
	if d.RevisionSHA != "" && d.RevisionSHA != d.RevisionID {
		if revision != "" {
			revision += " · " + shortSHA(d.RevisionSHA)
		} else {
			revision = shortSHA(d.RevisionSHA)
		}
	}
	if d.RevisionRef != "" {
		if revision != "" {
			revision += " · " + d.RevisionRef
		} else {
			revision = d.RevisionRef
		}
	}
	if revision != "" {
		lines = append(lines, m.labelValue("Revision", revision))
	}
	return lines
}

func (m Model) detailRepoLines() []string {
	repo := m.detail.Repository
	if repo == nil {
		return nil
	}
	lines := []string{m.labelValue("Repository", none(repo.URL))}
	if repo.ID != "" {
		lines = append(lines, m.indentValue("Id", repo.ID))
	}
	if repo.AuthMethod != "" {
		lines = append(lines, m.indentValue("Auth", repo.AuthMethod))
	}
	if repo.Health != "" {
		lines = append(lines, m.indentValue("Health", repo.Health))
	}
	if repo.Error != "" {
		lines = append(lines, m.indentValue("Error", m.theme.Danger.Render(repo.Error)))
	}
	return lines
}

func (m Model) detailConfigLines() []string {
	if len(m.detail.Configuration) == 0 {
		return []string{m.labelValue("Config", "<none>")}
	}
	lines := []string{m.labelValue("Config", "")}
	for _, entry := range m.detail.Configuration {
		value := strings.ReplaceAll(entry.Value, "\n", " ")
		lines = append(lines, m.indentValue(entry.Name, none(value)))
	}
	return lines
}

func (m Model) detailComponentLines() []string {
	total := len(m.detail.Components)
	if total == 0 {
		return []string{m.labelValue("Components", "<none>")}
	}
	lines := []string{m.labelValue("Components", fmt.Sprintf("%d / %d synced", m.detail.Synced, total))}
	lines = append(lines, m.theme.Muted.Render("    "+pad("NAME", 16)+pad("KIND", 14)+pad("NS", 12)+pad("STATE", 10)+"SYNC"))
	for _, c := range m.detail.Components {
		ns := c.Namespace
		if ns == "" {
			ns = "-"
		}
		state := c.State
		if state == "" {
			state = "-"
		}
		synced := "false"
		if c.Synced {
			synced = "true"
		}
		row := "    " + pad(none(c.Name), 16) + pad(none(c.Kind), 14) + pad(ns, 12) + pad(state, 10) + synced
		lines = append(lines, row)
	}
	return lines
}

func (m Model) detailErrorLines() []string {
	if len(m.detail.Errors) == 0 {
		return []string{m.labelValue("Errors", "<none>")}
	}
	lines := []string{m.theme.Danger.Render(fmt.Sprintf("Errors      %d", len(m.detail.Errors)))}
	for _, item := range m.detail.Errors {
		source := item.Source
		if source == "" {
			source = "—"
		}
		lines = append(lines, m.theme.Danger.Render("    "+source))
		if item.Message != "" {
			lines = append(lines, m.theme.Muted.Render("      "+item.Message))
		}
	}
	return lines
}

func (m Model) indentValue(label, value string) string {
	return "    " + m.labelValue(label, value)
}

func none(value string) string {
	if strings.TrimSpace(value) == "" {
		return "—"
	}
	return value
}

func (m Model) labelValue(label, value string) string {
	label += strings.Repeat(" ", max(1, 12-len(label)))
	return label + " " + value
}

func (m Model) statusBadge(status string) string {
	switch strings.ToUpper(status) {
	case "HEALTHY", "SYNCED":
		return m.theme.Success.Render(status)
	case "FAILED":
		return m.theme.Danger.Render(status)
	case "PAUSED", "STALE":
		return m.theme.Warning.Render(status)
	default:
		if status == "" {
			return m.theme.Muted.Render("UNKNOWN")
		}
		return m.theme.Muted.Render(status)
	}
}

func pad(value string, width int) string {
	value = ansi.Truncate(value, width, "…")
	if lipgloss.Width(value) >= width {
		return value
	}
	return value + strings.Repeat(" ", width-lipgloss.Width(value))
}

func shortSHA(value string) string {
	if len(value) > 8 {
		return value[:8]
	}
	return value
}
