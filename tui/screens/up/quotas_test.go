package up

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/pluralsh/plural-cli/pkg/provider/preflights"
	pkgup "github.com/pluralsh/plural-cli/pkg/up"
)

func quotaModel(t *testing.T) Model {
	t.Helper()
	m := testModel(t)
	m.mode = modeDone
	m.provider = m.providers[0]
	m.flow = m.flows[0]
	m.quota.check = func(context.Context, bool) (*pkgup.QuotaReview, error) {
		return &pkgup.QuotaReview{Region: "us-east-2", Rows: []preflights.Quota{
			{Name: "EKS clusters", Needed: 1, Used: 2, Limit: 100},
			{Name: "VPCs (incl. core-infra)", Needed: 3, Used: 3, Limit: 5, Advisory: true},
			{Name: "EC2 on-demand standard vCPUs", Used: 24, Needed: 12, Limit: 32, Guidance: "3× t3.xlarge workers for the management node group", URL: "https://us-east-2.console.aws.amazon.com/servicequotas/home/services/ec2/quotas/L-1216C47A"},
			{Name: "VPCs", Used: 3, Needed: 1, Limit: 5},
			{Name: "Internet gateways", Needed: 1, Used: 1, Limit: 5},
			{Name: "EBS gp3 storage (TiB)", Needed: 150.0 / 1024, Used: 3, Limit: 50},
			{Name: "IAM roles", Needed: 20, Used: 200, Limit: 1000},
		}}, nil
	}
	return m
}

func quotaKey(m Model, k rune) (Model, tea.Cmd) {
	key := tea.KeyPressMsg{Code: k}
	if k == 'r' || k == 'l' || k == 'o' {
		key.Text = string(k)
	}
	return m.Update(key)
}

func drainQuotas(t *testing.T, m Model, cmd tea.Cmd) Model {
	t.Helper()
	if m.mode != modeQuotaCheck || cmd == nil {
		t.Fatalf("expected running quota check: %d", m.mode)
	}
	for _, step := range cmd().(tea.BatchMsg) {
		if msg, ok := step().(quotaMsg); ok {
			m, _ = m.Update(msg)
			return m
		}
	}
	t.Fatal("quota command missing")
	return m
}

func confirmDeployment(t *testing.T, m Model) (Model, tea.Cmd) {
	t.Helper()
	m, cmd := quotaKey(m, tea.KeyEnter)
	if m.mode != modeAffirmDeploy || cmd != nil || m.quota.pending != nil {
		t.Fatalf("expected confirmation before quotas, got %d", m.mode)
	}
	return quotaKey(m, tea.KeyEnter)
}

func quotaGolden(t *testing.T) Model {
	t.Helper()
	m, cmd := confirmDeployment(t, quotaModel(t))
	return drainQuotas(t, m, cmd)
}

func TestNewAWSRepoGeneratesBeforeConfirmationAndQuotas(t *testing.T) {
	m := testModelOutsideGit(t, fakeProber{})
	m.domainLoader = func() domainMsg { return domainMsg{skip: true} }
	m = startupKey(t, chooseMode(t, m, 's'), 'r')
	m, cmd := m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	m = drainProbe(t, m, cmd)
	m.formInput.SetValue("demo")
	m, _ = quotaKey(m, tea.KeyEnter)
	m, _ = quotaKey(m, tea.KeyEnter)
	m = finishToSelected(t, m)
	runner := m.runner.(*stubRunner)
	if m.scmRepo != "demo-repo" || len(runner.calls) != 0 || !strings.Contains(m.View(80, 24), "download bootstrap") {
		t.Fatalf("expected a generation plan for the new repo:\n%s", m.View(80, 24))
	}
	m.quota.check = quotaModel(t).quota.check
	m, cmd = quotaKey(m, tea.KeyEnter)
	if m.mode != modeRunning || cmd == nil {
		t.Fatal("Plan did not start generation")
	}
	m, _ = quotaKey(m, tea.KeyEnter)
	if m.mode != modeRunning {
		t.Fatal("Enter bypassed an in-progress generation")
	}
	m = drainRun(t, m, cmd)
	if m.mode != modeDone || len(runner.calls) != 1 || len(runner.deploys) != 0 || m.quota.pending != nil {
		t.Fatal("expected to stop for file review after generation")
	}
	m, cmd = confirmDeployment(t, m)
	m = drainQuotas(t, m, cmd)
	if m.mode != modeQuotaReview || len(runner.calls) != 1 || len(runner.deploys) != 0 {
		t.Fatal("expected quota review without regenerating or deploying")
	}
}

func TestCloudGoesDirectlyFromGeneratedFilesToQuotas(t *testing.T) {
	m := quotaModel(t)
	m.flow.Cloud = true
	m, cmd := quotaKey(m, tea.KeyEnter)
	m = drainQuotas(t, m, cmd)
	if m.mode != modeQuotaReview || len(m.runner.(*stubRunner).deploys) != 0 {
		t.Fatal("cloud should skip the self-hosted prompt and still review quotas")
	}
}

func TestQuotaReviewBlockedThenRechecked(t *testing.T) {
	m := quotaGolden(t)
	view := m.View(80, 24)
	for _, part := range []string{"1 blocked", "1 warning ", "5 ready", "Short by 4", "at least 36", "r recheck"} {
		if !strings.Contains(view, part) {
			t.Fatalf("missing %q:\n%s", part, view)
		}
	}
	if m.quota.cursor != 0 || !m.quota.review.Rows[0].Blocked() || strings.Contains(view, "enter deploy") {
		t.Fatal(view)
	}
	m, cmd := quotaKey(m, tea.KeyEnter)
	if cmd != nil || m.mode != modeQuotaReview {
		t.Fatal("blocked deployment continued")
	}
	m, _ = quotaKey(m, 'l')
	if !strings.Contains(m.View(80, 24), "servicequotas") {
		t.Fatal("missing quota link")
	}
	m, _ = quotaKey(m, tea.KeyEsc)
	m, _ = quotaKey(m, tea.KeyDown)
	if !strings.Contains(m.View(80, 24), "Advisory only") {
		t.Fatal(m.View(80, 24))
	}
	m, _ = quotaKey(m, tea.KeyEnd)
	if !strings.Contains(m.View(80, 24), "IAM roles") {
		t.Fatal("could not scroll to last row")
	}
	m.quota.check = func(context.Context, bool) (*pkgup.QuotaReview, error) {
		return &pkgup.QuotaReview{Rows: []preflights.Quota{{Name: "Advisory", Advisory: true, Unknown: true}}}, nil
	}
	m, cmd = quotaKey(m, 'r')
	m = drainQuotas(t, m, cmd)
	if m.quota.retries != 1 || !strings.Contains(m.View(80, 24), "Ready with warnings") {
		t.Fatal(m.View(80, 24))
	}
	m, _ = quotaKey(m, tea.KeyEnter)
	if m.mode != modeDeploying {
		t.Fatal("warnings should allow deployment")
	}
	m = drainDeploy(t, m)
	calls := m.runner.(*stubRunner).deploys
	if len(calls) != 1 || calls[0].Quotas == nil || calls[0].IgnorePreflights {
		t.Fatal("review was not passed to deployment")
	}
}

func TestQuotaCancelAndLateReply(t *testing.T) {
	m, _ := confirmDeployment(t, quotaModel(t))
	old := m.quota.pending
	m, _ = quotaKey(m, tea.KeyEsc)
	if m.mode != modeDone || old.Err() == nil {
		t.Fatal("cancel did not return to generated files")
	}
	m, cmd := confirmDeployment(t, m)
	m, _ = m.Update(quotaMsg{ctx: old, review: &pkgup.QuotaReview{Skipped: "stale"}})
	if m.mode != modeQuotaCheck {
		t.Fatal("stale quota response was applied")
	}
	m = drainQuotas(t, m, cmd)
	m, _ = quotaKey(m, tea.KeyEsc)
	if m.mode != modeDone || m.quota.review != nil {
		t.Fatal("abandoned review was retained")
	}
}

func TestQuotaBrowserFallbackFollowsSelection(t *testing.T) {
	m := quotaGolden(t)
	failure := quotaLinkMsg{review: m.quota.review, cursor: m.quota.cursor, err: errors.New("browser unavailable")}
	m, _ = m.Update(failure)
	if !strings.Contains(m.View(80, 24), "servicequotas") {
		t.Fatal("expected a visible link when the browser could not open")
	}
	m, _ = quotaKey(m, tea.KeyEsc)
	m, _ = quotaKey(m, tea.KeyDown)
	m, _ = m.Update(failure)
	if m.quota.showLink {
		t.Fatal("late browser error opened a link for a different resource")
	}
}

func TestQuotaReviewFailureLimit(t *testing.T) {
	m := quotaModel(t)
	m.quota.check = func(context.Context, bool) (*pkgup.QuotaReview, error) {
		return nil, errors.New("sensitive provider details")
	}
	m, cmd := confirmDeployment(t, m)
	for n := 0; n <= pkgup.MaxQuotaPreflightRetries; n++ {
		m = drainQuotas(t, m, cmd)
		view := m.View(80, 24)
		if strings.Contains(view, "sensitive") || strings.Contains(view, "enter deploy") || !strings.Contains(view, "Unable to verify") {
			t.Fatal(view)
		}
		m, cmd = quotaKey(m, 'r')
	}
	if cmd != nil || m.mode != modeQuotaReview || m.quota.canDeploy() {
		t.Fatal("retry limit was not enforced")
	}
}

func TestQuotaReviewSkipsIneligibleFlows(t *testing.T) {
	for _, which := range []string{"dry", "ignore", "byok", "generate error"} {
		m := quotaModel(t)
		expected := modeDeploying
		switch which {
		case "dry":
			m.flow.DryRun = true
			expected = modeDone
		case "ignore":
			m.ignorePreflights = true
		case "byok":
			m.provider = m.providers[3]
		case "generate error":
			m.runErr = errors.New("generate failed")
			expected = modeDone
		}
		if expected == modeDeploying {
			m, _ = confirmDeployment(t, m)
		} else {
			m, _ = quotaKey(m, tea.KeyEnter)
		}
		if m.mode != expected {
			t.Errorf("%s reached mode %d", which, m.mode)
		}
	}
}

func TestQuotaLinksAreRestrictedToCloudConsoles(t *testing.T) {
	for _, link := range []string{"https://portal.azure.com/#myQuotas", "https://console.cloud.google.com/iam-admin/quotas", "https://us-west-2.console.aws.amazon.com/servicequotas"} {
		if !validQuotaURL(link) {
			t.Errorf("valid quota link rejected: %s", link)
		}
	}
	for _, link := range []string{"http://portal.azure.com", "https://portal.azure.com.example.org", "https://example.org@console.cloud.google.com", "file:///tmp/other"} {
		if validQuotaURL(link) {
			t.Errorf("unexpected link accepted: %s", link)
		}
	}
}
