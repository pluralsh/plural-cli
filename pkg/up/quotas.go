package up

import (
	"context"
	"fmt"

	"github.com/pluralsh/plural-cli/pkg/api"
	"github.com/pluralsh/plural-cli/pkg/provider/preflights"
)

// QuotaReview holds the read-only result and ties approval to the exact
// deployment context that was checked. Blocked reviews cannot deploy.
type QuotaReview struct {
	Region   string
	Rows     []preflights.Quota
	Skipped  string
	approved *Context
}

// CheckQuotas is the non-interactive counterpart of the CLI retry loop.
// It does not create buckets, run Terraform, or prompt on stdin.
func (c *Context) CheckQuotas(ctx context.Context) (*QuotaReview, error) {
	review := &QuotaReview{Region: c.Provider.Region(), Skipped: c.quotaSkipReason()}
	if review.Skipped == "" {
		for _, check := range c.Provider.QuotaPreflights() {
			if check.Quotas == nil {
				return nil, fmt.Errorf("no quota reader for %s", check.Name)
			}
			rows, err := check.Quotas(ctx, c.Cloud)
			if err != nil {
				return nil, err
			}
			review.Rows = append(review.Rows, rows...)
		}
		if len(review.Rows) == 0 {
			return nil, fmt.Errorf("no quota data returned for %s", c.Provider.Name())
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, row := range review.Rows {
		if row.Blocked() {
			return review, nil
		}
	}
	review.approved = c
	return review, nil
}

// Deploy runs the reviewed configuration once, without a second CLI survey.
func (r *QuotaReview) Deploy(commit func() error, importID, cloudCluster string) error {
	if r == nil || r.approved == nil {
		return fmt.Errorf("a successful quota review is required before deployment")
	}
	c := r.approved
	r.approved = nil
	if c.Cloud {
		c.SetImportCluster(importID)
		c.CloudCluster = cloudCluster
	}
	if c.Provider.Name() == api.BYOK {
		return c.Deploy(commit)
	}
	return c.deployInfrastructure(commit)
}
