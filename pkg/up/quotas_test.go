package up

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/pluralsh/plural-cli/pkg/manifest"
	"github.com/pluralsh/plural-cli/pkg/provider"
	"github.com/pluralsh/plural-cli/pkg/provider/preflights"
)

var errTestBucket = errors.New("stop at bucket creation")

type quotaProvider struct {
	provider.TestProvider
	rows            []preflights.Quota
	err             error
	checks, buckets int
	cloud           bool
}

func (p *quotaProvider) CreateBucket() error { p.buckets++; return errTestBucket }
func (p *quotaProvider) QuotaPreflights() []*preflights.Preflight {
	return []*preflights.Preflight{preflights.NewQuotaCheck("Test", false, func(ctx context.Context, cloud bool) ([]preflights.Quota, error) {
		p.checks++
		p.cloud = cloud
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return p.rows, p.err
	})}
}

func TestQuotaReviewProtectsDeploy(t *testing.T) {
	t.Chdir(t.TempDir())
	p := &quotaProvider{rows: []preflights.Quota{{Name: "CPU", Needed: 12, Limit: 8, Issue: "short by 4"}}}
	c := &Context{Provider: p, Cloud: true}
	review, err := c.CheckQuotas(t.Context())
	if err != nil || p.checks != 1 || !p.cloud || p.buckets != 0 {
		t.Fatalf("expected a read-only cloud check: %v", err)
	}
	if err := review.Deploy(nil, "", ""); err == nil || p.buckets != 0 {
		t.Fatal("blocked review started deployment")
	}
	p.rows[0].Advisory = true
	review, err = c.CheckQuotas(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := review.Deploy(nil, "mgmt", "cluster"); !errors.Is(err, errTestBucket) {
		t.Fatalf("warning blocked deployment: %v", err)
	}
	if p.checks != 2 || p.buckets != 1 || c.ImportCluster == nil || *c.ImportCluster != "mgmt" || c.CloudCluster != "cluster" {
		t.Fatal("approved deployment repeated checks or lost Cloud settings")
	}
	if err := review.Deploy(nil, "", ""); err == nil || p.buckets != 1 {
		t.Fatal("review was reused")
	}
}

func TestQuotaReviewSkipsResumeAndIgnore(t *testing.T) {
	t.Chdir(t.TempDir())
	p := &quotaProvider{}
	c := &Context{Provider: p, Manifest: &manifest.ProjectManifest{Checkpoint: "init"}}
	checkSkip := func() {
		t.Helper()
		review, err := c.CheckQuotas(t.Context())
		if err != nil || review.Skipped == "" || p.checks != 0 {
			t.Fatalf("expected skip: %v", err)
		}
	}
	checkSkip()
	c.Manifest.Checkpoint = "unrecognized"
	p.rows = []preflights.Quota{{Name: "CPU", Needed: 1, Limit: 2}}
	if review, err := c.CheckQuotas(t.Context()); err != nil || review.Skipped != "" || p.checks != 1 {
		t.Fatal("an unknown checkpoint bypassed the quota check")
	}
	p.checks = 0
	c.Manifest.Checkpoint = ""
	c.IgnorePreflights(true)
	checkSkip()
	c.IgnorePreflights(false)
	if err := os.MkdirAll("terraform/mgmt", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("terraform/mgmt/terraform.tfstate", []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	checkSkip()
}

func TestQuotaReadFailuresDoNotAllowDeploy(t *testing.T) {
	t.Chdir(t.TempDir())
	p := &quotaProvider{err: errors.New("denied")}
	c := &Context{Provider: p}
	if review, err := c.CheckQuotas(t.Context()); !errors.Is(err, p.err) || review != nil {
		t.Fatal("expected query error")
	}
	p.err = nil
	if review, err := c.CheckQuotas(t.Context()); err == nil || review != nil {
		t.Fatal("empty result should fail closed")
	}
	p.rows = []preflights.Quota{{Name: "IP", Unknown: true}}
	review, err := c.CheckQuotas(t.Context())
	if err != nil || review.Deploy(nil, "", "") == nil || p.buckets != 0 {
		t.Fatal("unverified required quota allowed deployment")
	}
}

func TestCLIQuotaRetryLimitAndCancellation(t *testing.T) {
	t.Chdir(t.TempDir())
	p := &quotaProvider{rows: []preflights.Quota{{Name: "CPU", Needed: 2, Limit: 1, Issue: "CPU capacity"}}}
	c := &Context{Provider: p}
	t.Setenv("PLURAL_UP_AFFIRM_QUOTAS_FIXED", "false")
	if err := c.Deploy(nil); err == nil || !strings.Contains(err.Error(), "cancelled") || p.checks != 1 {
		t.Fatalf("cancel: %v", err)
	}
	t.Setenv("PLURAL_UP_AFFIRM_QUOTAS_FIXED", "true")
	p.checks = 0
	err := c.Deploy(nil)
	if err == nil || !strings.Contains(err.Error(), "CPU capacity") || p.checks != 1+MaxQuotaPreflightRetries || p.buckets != 0 {
		t.Fatalf("retry limit: %v", err)
	}
}
