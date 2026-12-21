package up

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/pluralsh/plural-cli/pkg/api"
	"github.com/pluralsh/plural-cli/pkg/provider/preflights"
)

// A partial apply can create the management cluster before Up saves its first
// checkpoint. The local backend metadata alone also exists after init or destroy,
// so only skip new-cluster quotas if the active state lists the cluster itself.
func (c *Context) managementClusterInRemoteState(ctx context.Context) bool {
	const dir = "terraform/mgmt"
	dataDir := os.Getenv("TF_DATA_DIR")
	if dataDir == "" {
		dataDir = ".terraform"
	}
	if !filepath.IsAbs(dataDir) {
		dataDir = filepath.Join(dir, dataDir)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "terraform.tfstate")); err != nil {
		return false
	}

	var address string
	switch c.Provider.Name() {
	case api.ProviderAzure:
		address = "module.mgmt.module.aks.azurerm_kubernetes_cluster.main"
	case api.ProviderAWS:
		address = "module.mgmt.module.eks.aws_eks_cluster.this"
	case api.ProviderGCP, api.ProviderGCPDeprecated:
		address = "module.mgmt.module.gke.google_container_cluster.primary"
	default:
		return false
	}

	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "terraform", "state", "list", address)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "TF_INPUT=0")
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	for _, line := range strings.Fields(string(out)) {
		// Terraform includes an index for resources declared with count.
		if resource, _, _ := strings.Cut(line, "["); resource == address {
			return true
		}
	}
	return false
}

// QuotaReview holds the read-only result and ties approval to the exact
// deployment context that was checked. Blocked reviews cannot deploy.
type QuotaReview struct {
	Region   string
	Rows     []preflights.Quota
	Skipped  string
	approved *Context
}

// CheckQuotas is the non-interactive counterpart of the CLI retry loop.
// It may read existing Terraform state, but never initializes or applies it.
func (c *Context) CheckQuotas(ctx context.Context) (*QuotaReview, error) {
	review := &QuotaReview{Region: c.Provider.Region(), Skipped: c.quotaSkipReason(ctx)}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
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
