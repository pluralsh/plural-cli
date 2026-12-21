package gcp

import (
	"context"
	"fmt"
	"strings"

	"cloud.google.com/go/serviceusage/apiv1/serviceusagepb"
	"github.com/pluralsh/console/go/polly/algorithms"

	"github.com/pluralsh/plural-cli/pkg/provider/permissions"
	provUtils "github.com/pluralsh/plural-cli/pkg/provider/utils"
	"github.com/pluralsh/plural-cli/pkg/utils"
)

type PreflightCheck string

const (
	PreflightCheckEnabledServices           = PreflightCheck("[User] Enabled Services")
	PreflightCheckServiceAccountPermissions = PreflightCheck("[User] Test Permissions")
)

// CheckProject runs the CLI's project checks before a workspace exists.
// The wizard renders the results itself, so avoid writing to the terminal.
func CheckProject(ctx context.Context, projectID string) error {
	if err := checkEnabledServices(ctx, projectID); err != nil {
		return err
	}
	_, err := checkPermissions(ctx, projectID)
	return err
}

func (in *Provider) validateEnabled() error {
	return checkEnabledServices(context.Background(), in.Project())
}

func checkEnabledServices(ctx context.Context, projectID string) error {
	c, err := ServiceUsageClient()
	if err != nil {
		return err
	}

	errEnabled := fmt.Errorf("you don't have necessary services enabled, please run: `gcloud services enable serviceusage.googleapis.com cloudresourcemanager.googleapis.com container.googleapis.com` with an owner of the project to enable or enable them in the GCP console")
	services := algorithms.Map([]string{
		"serviceusage.googleapis.com",
		"cloudresourcemanager.googleapis.com",
		"container.googleapis.com",
	}, func(name string) string { return fmt.Sprintf("projects/%s/services/%s", projectID, name) })
	parent := fmt.Sprintf("projects/%s", projectID)
	req := &serviceusagepb.BatchGetServicesRequest{
		Parent: parent,
		Names:  services,
	}
	resp, err := c.BatchGetServices(ctx, req)
	if err != nil {
		utils.LogError().Println(err)
		return fmt.Errorf("could not check required GCP services for project %s (serviceusage.googleapis.com, cloudresourcemanager.googleapis.com, container.googleapis.com): make sure your service account has the serviceusage.services.list permission", projectID)
	}

	missing := algorithms.Filter(resp.Services, func(svc *serviceusagepb.Service) bool {
		return svc.State != serviceusagepb.State_ENABLED
	})

	if len(missing) > 0 {
		services := algorithms.Map(missing, func(svc *serviceusagepb.Service) string { return svc.Name })
		enableReq := &serviceusagepb.BatchEnableServicesRequest{
			Parent:     parent,
			ServiceIds: services,
		}
		utils.LogError().Printf("Attempting to enable services %v", services)
		if err := tryToEnableServices(ctx, c, enableReq); err != nil {
			return errEnabled
		}
	}

	return nil
}

func (in *Provider) validatePermissions() error {
	utils.LogInfo().Println("Checking GCP roles/permissions")
	missing, err := checkPermissions(context.Background(), in.Project())
	if len(missing) > 0 {
		utils.Error("\u2700\n")
		for _, perm := range missing {
			utils.LogError().Printf("Recommended GCP permissions %s \n", perm)
			provUtils.FailedPermission(perm)
		}
	}
	return err
}

func checkPermissions(ctx context.Context, projectID string) ([]string, error) {
	if _, err := lookupProject(projectID); err != nil {
		return nil, err
	}

	checker, err := permissions.NewGcpChecker(ctx, projectID)
	if err != nil {
		return nil, err
	}
	missing, err := checker.MissingPermissions()
	if err != nil {
		return nil, fmt.Errorf("failed to check GCP permissions for project %s: %w", projectID, err)
	}

	if len(missing) == 0 {
		return nil, nil
	}

	return missing, fmt.Errorf(
		"your GCP user is missing permissions for project %s: %s, if you aren't comfortable granting these permissions, consider creating a separate GCP project for plural resources and adding required roles to your identity",
		projectID,
		strings.Join(missing, ", "),
	)
}
