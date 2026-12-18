package up

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/pkg/browser"

	upbridge "github.com/pluralsh/plural-cli/pkg/bridge/up"
	"github.com/pluralsh/plural-cli/pkg/provider/preflights"
	pkgup "github.com/pluralsh/plural-cli/pkg/up"
	"github.com/pluralsh/plural-cli/tui/components/page"
)

type quotaState struct {
	check             func(context.Context, bool) (*pkgup.QuotaReview, error)
	pending           context.Context
	cancel            context.CancelFunc
	review            *pkgup.QuotaReview
	err               error
	cursor, retries   int
	blocked, warnings int
	showLink          bool
}

type quotaMsg struct {
	ctx    context.Context
	review *pkgup.QuotaReview
	err    error
}

type quotaLinkMsg struct {
	review *pkgup.QuotaReview
	cursor int
	err    error
}

func (q *quotaState) clear() {
	if q.cancel != nil {
		q.cancel()
	}
	*q = quotaState{check: q.check}
}

func (m Model) needsQuotas() bool {
	return !m.flow.DryRun && !m.ignorePreflights && m.provider.ID != "byok"
}

func (m Model) deployHint() string {
	switch {
	case m.provider.ID == "byok":
		return "Using your existing cluster. Cloud quotas do not apply."
	case m.ignorePreflights:
		return "Quota checks are disabled. Deployment will skip limit checks."
	default:
		return "Review cloud quotas before deploying. This check is read-only."
	}
}

func (m Model) beginQuotas(retries int) (Model, tea.Cmd) {
	m.quota.clear()
	m.mode = modeQuotaCheck
	m.quota.retries = retries
	ctx, cancel := context.WithTimeout(m.ctx, 3*time.Minute)
	m.quota.pending, m.quota.cancel = ctx, cancel
	check := m.quota.check
	if check == nil {
		check = upbridge.CheckQuotas
	}
	cloud := m.flow.Cloud
	return m, tea.Batch(m.spinner.Tick, func() tea.Msg {
		review, err := check(ctx, cloud)
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return quotaMsg{ctx, review, err}
	})
}

func quotaRank(row preflights.Quota) int {
	switch {
	case row.Blocked():
		return 0
	case row.Failed():
		return 1
	default:
		return 2
	}
}

func (m Model) applyQuotas(msg quotaMsg) (Model, tea.Cmd) {
	q := &m.quota
	if m.mode != modeQuotaCheck || q.pending != msg.ctx {
		return m, nil
	}
	q.cancel()
	q.pending, q.cancel = nil, nil
	m.mode = modeQuotaReview
	if msg.err != nil {
		q.err = msg.err
		return m, nil
	}
	if msg.review == nil || (len(msg.review.Rows) == 0 && msg.review.Skipped == "") {
		q.err = fmt.Errorf("no quota data returned")
		return m, nil
	}
	q.review = msg.review
	slices.SortStableFunc(q.review.Rows, func(a, b preflights.Quota) int { return quotaRank(a) - quotaRank(b) })
	for _, row := range q.review.Rows {
		if row.Blocked() {
			q.blocked++
		} else if row.Failed() {
			q.warnings++
		}
	}
	return m, nil
}

func (q quotaState) canDeploy() bool {
	return q.review != nil && q.err == nil && q.blocked == 0
}

func (m Model) updateQuotas(action keyAction, key tea.KeyPressMsg) (Model, tea.Cmd) {
	q := &m.quota
	if action == keyActionBack {
		if q.showLink {
			q.showLink = false
			return m, nil
		}
		q.clear()
		m.mode = modeDone
		return m, nil
	}
	if m.mode == modeQuotaCheck {
		return m, nil
	}
	if keyText(key) == "r" && q.retries < pkgup.MaxQuotaPreflightRetries {
		return m.beginQuotas(q.retries + 1)
	}
	if action == keyActionConfirm && q.canDeploy() && !q.showLink {
		return m.beginDeploy()
	}
	if q.review == nil || len(q.review.Rows) == 0 {
		return m, nil
	}
	last := len(q.review.Rows) - 1
	switch action {
	case keyActionUp:
		q.cursor = max(0, q.cursor-1)
	case keyActionDown:
		q.cursor = min(last, q.cursor+1)
	case keyActionHome:
		q.cursor = 0
	case keyActionEnd:
		q.cursor = last
	case keyActionPgUp:
		q.cursor = max(0, q.cursor-quotaWindow(m.viewH))
	case keyActionPgDown:
		q.cursor = min(last, q.cursor+quotaWindow(m.viewH))
	default:
		link := q.review.Rows[q.cursor].URL
		switch keyText(key) {
		case "l":
			if validQuotaURL(link) {
				q.showLink = !q.showLink
			}
		case "o":
			if validQuotaURL(link) {
				review, cursor := q.review, q.cursor
				return m, func() tea.Msg { return quotaLinkMsg{review, cursor, browser.OpenURL(link)} }
			}
		}
		return m, nil
	}
	q.showLink = false
	return m, nil
}

// Only open the cloud consoles used by the provider checks. The region and
// project components may come from a workspace supplied by someone else.
func validQuotaURL(link string) bool {
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return false
	}
	host := u.Hostname()
	return host == "portal.azure.com" || host == "console.cloud.google.com" || strings.HasSuffix(host, ".console.aws.amazon.com")
}

func (m Model) quotaStatus() string {
	switch {
	case m.quota.err != nil:
		return m.theme.Danger.Render("Check failed")
	case m.quota.blocked > 0:
		return m.theme.Danger.Render("Deployment blocked")
	case m.quota.review != nil && m.quota.review.Skipped != "":
		return m.theme.Muted.Render("Resuming")
	case m.quota.warnings > 0:
		return m.theme.Warning.Render("Ready with warnings")
	default:
		return m.theme.Success.Render("Ready to deploy")
	}
}

func quotaWindow(height int) int { return max(5, min(15, height-19)) }

func (m Model) viewQuotas(width, height int) (string, string) {
	q := m.quota
	heading := "Cloud quotas · " + m.provider.Title
	if m.mode == modeQuotaCheck {
		lines := []string{"", m.spinner.View() + "  Reading regional limits and current usage…", "",
			m.theme.Muted.Render("No resources will be created during this check.")}
		return page.Panel(m.theme, heading, lines, width, 9, true), "esc cancel"
	}
	retry := fmt.Sprintf("Rechecks %d/%d", q.retries, pkgup.MaxQuotaPreflightRetries)
	help := "esc back"
	if q.retries < pkgup.MaxQuotaPreflightRetries {
		help = "r recheck · " + help
	}
	if q.canDeploy() {
		help = "enter deploy · " + help
	}
	if q.err != nil {
		advice := "Check your cloud login, region and permissions to read quotas."
		if errors.Is(q.err, context.DeadlineExceeded) {
			advice = "The check timed out. Check your connection and try again."
		}
		lines := []string{m.theme.Danger.Render("Unable to verify quota availability."), "",
			advice,
			m.theme.Muted.Render(providerHint(m.provider.ID)), "", retry}
		if q.retries == pkgup.MaxQuotaPreflightRetries {
			lines = append(lines, "Return to the generated files to start a new check.")
		}
		return page.Panel(m.theme, heading, lines, width, 11, true), help
	}
	if q.review.Region != "" {
		heading += " · " + q.review.Region
	}
	if q.review.Skipped != "" {
		return page.Panel(m.theme, heading, []string{"", "Quota checks skipped.", q.review.Skipped}, width, 8, true), "enter deploy · esc back"
	}
	if q.showLink {
		row := q.review.Rows[q.cursor]
		link := strings.Split(ansi.Hardwrap(row.URL, width-5, false), "\n")
		lines := make([]string, 0, len(link)+4)
		lines = append(lines, row.Name, "", "Open this page to review your quota or request an increase.", "")
		lines = append(lines, link...)
		return page.Panel(m.theme, heading, lines, width, 14, true), "o open in browser · esc return to quotas"
	}
	visible := quotaWindow(height)
	rows := q.review.Rows
	start, end := optionWindow(q.cursor, len(rows), visible)
	inner := width - 4
	lines := []string{m.quotaSummary(retry), "",
		m.theme.Muted.Render(quotaColumns(inner, "Resource", "Needed", "Free", "Limit", "Status"))}
	for i := start; i < end; i++ {
		lines = append(lines, m.quotaRow(rows[i], i == q.cursor, inner))
	}
	lines = append(lines, "", m.theme.Muted.Render(fmt.Sprintf("%d of %d", q.cursor+1, len(rows)))+"   "+m.theme.Title.Render(rows[q.cursor].Name))
	lines = append(lines, m.quotaDetail(rows[q.cursor], inner)...)
	if validQuotaURL(rows[q.cursor].URL) {
		if width < 96 && q.canDeploy() {
			help = "o/l · " + help
		} else {
			help = "o open · l link · " + help
		}
	}
	if width < 96 {
		help = "↑/↓ · " + help
	} else {
		help = "↑/↓ select · " + help
	}
	return page.Panel(m.theme, heading, lines, width, visible+12, true), help
}

func (m Model) quotaSummary(retry string) string {
	q := m.quota
	blocked, warnings := fmt.Sprintf("%d blocked", q.blocked), fmt.Sprintf("%d warnings", q.warnings)
	if q.blocked > 0 {
		blocked = m.theme.Danger.Render(blocked)
	}
	if q.warnings == 1 {
		warnings = "1 warning"
	}
	if q.warnings > 0 {
		warnings = m.theme.Warning.Render(warnings)
	}
	ready := fmt.Sprintf("%d ready", len(q.review.Rows)-q.blocked-q.warnings)
	return fmt.Sprintf("%s   %s   %s     %s", blocked, warnings, m.theme.Success.Render(ready), retry)
}

func quotaColumns(width int, name, need, free, limit, status string) string {
	n := max(12, width-38)
	label := ansi.Truncate(name, n, "…")
	return label + strings.Repeat(" ", max(0, n-ansi.StringWidth(label))) + fmt.Sprintf(" %8s %8s %8s  %-8s", need, free, limit, status)
}

func quotaNumber(n float64) string {
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.3f", n), "0"), ".")
}

func (m Model) quotaRow(row preflights.Quota, selected bool, width int) string {
	status, style := "Ready", m.theme.Success
	if row.Blocked() {
		status, style = "Blocked", m.theme.Danger
	} else if row.Failed() {
		status, style = "Warning", m.theme.Warning
	}
	free, limit := quotaNumber(max(0, row.Limit-row.Used)), quotaNumber(row.Limit)
	if row.Unknown {
		free, limit = "—", "—"
	}
	prefix := "  "
	if selected {
		prefix = "› "
	}
	line := quotaColumns(width, prefix+row.Name, quotaNumber(row.Needed), free, limit, status)
	text := strings.TrimSuffix(line, fmt.Sprintf("%-8s", status))
	if selected {
		text = m.theme.Title.Render(text)
	}
	return text + style.Render(status)
}

func (m Model) quotaDetail(row preflights.Quota, width int) []string {
	var detail string
	switch {
	case row.Unknown:
		detail = "Limit unavailable. Check access to this quota in the provider console."
	case row.Failed():
		detail = fmt.Sprintf("Short by %s. Raise the limit to at least %s or free capacity.", quotaNumber(row.Used+row.Needed-row.Limit), quotaNumber(row.Used+row.Needed))
	default:
		detail = fmt.Sprintf("%s used now · %s free after deployment", quotaNumber(row.Used), quotaNumber(row.Limit-row.Used-row.Needed))
	}
	lines := []string{detail}
	if row.Advisory {
		lines = append(lines, m.theme.Warning.Render("Advisory only. This check does not block deployment."))
	}
	if row.Guidance != "" {
		lines = append(lines, strings.Split(ansi.Wordwrap(row.Guidance, width-1, ""), "\n")...)
	}
	if m.quota.blocked > 0 {
		hint := "After the increase takes effect, press r to check again."
		switch {
		case m.quota.retries >= pkgup.MaxQuotaPreflightRetries:
			hint = "Recheck limit reached. Press Esc to return to the generated files."
		case !row.Blocked():
			hint = "Resolve the blocked quotas, then press r to check again."
		case row.Unknown:
			hint = "After restoring read access, press r to check again."
		}
		lines = append(lines, m.theme.Muted.Render(hint))
	}
	return lines
}
