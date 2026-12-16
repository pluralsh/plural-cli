package preflights

import (
	"context"
	"fmt"
	"strings"

	"github.com/pluralsh/plural-cli/pkg/utils"
)

// Quota describes one resource in the proposed deployment. Unknown limits
// remain distinct from zero capacity. Issue contains the CLI diagnostic.
type Quota struct {
	Name, Guidance, URL string
	Used, Needed, Limit float64
	Unknown, Advisory   bool
	Issue               string
}

func (q Quota) Blocked() bool { return !q.Advisory && q.Failed() }
func (q Quota) Failed() bool  { return q.Unknown || q.Used+q.Needed > q.Limit }

type QuotaCheck func(context.Context, bool) ([]Quota, error)

// NewQuotaCheck keeps the CLI's printed diagnostics and the TUI's read-only
// results on the same provider implementation.
func NewQuotaCheck(provider string, cloud bool, check QuotaCheck) *Preflight {
	return &Preflight{
		Name:   provider + " Quota Availability",
		Quotas: check,
		Callback: func() error {
			rows, err := check(context.Background(), cloud)
			if err != nil {
				return err
			}
			var failures, warnings []string
			for _, row := range rows {
				if !row.Failed() {
					continue
				}
				if row.Advisory {
					warnings = append(warnings, row.Issue)
				} else {
					failures = append(failures, row.Issue)
				}
			}
			if len(warnings) > 0 {
				utils.Warn("\nQuota warnings for upcoming core-infra (non-blocking — raise before approving that stack):\n")
				for _, warning := range warnings {
					utils.Warn("- %s\n", warning)
				}
			}
			if len(failures) > 0 {
				return fmt.Errorf("one or more %s quota limits need attention:\n- %s", provider, strings.Join(failures, "\n- "))
			}
			return nil
		},
	}
}
