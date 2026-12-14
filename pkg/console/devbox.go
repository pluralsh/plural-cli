package console

import (
	consoleclient "github.com/pluralsh/console/go/client"

	"github.com/pluralsh/plural-cli/pkg/api"
	consoleerrors "github.com/pluralsh/plural-cli/pkg/console/errors"
)

// The calls `plural devbox` needs to find the projects the service catalog set up for devices.

// ListProjects returns every project the user can read.
func (c *consoleClient) ListProjects() ([]*consoleclient.ProjectFragment, error) {
	var projects []*consoleclient.ProjectFragment
	var after *string
	for {
		result, err := c.client.ListProjects(c.ctx, after, nil, new(int64(100)), nil, nil)
		if err != nil {
			return nil, api.GetErrorResponse(err, "ListProjects")
		}
		if result == nil || result.Projects == nil {
			return projects, nil
		}
		for _, edge := range result.Projects.Edges {
			if edge != nil && edge.Node != nil {
				projects = append(projects, edge.Node)
			}
		}
		page := result.Projects.PageInfo
		if page.EndCursor == nil || !page.HasNextPage {
			return projects, nil
		}
		after = page.EndCursor
	}
}

// GetGlobalServiceByName returns nil, nil when there's no global service by that name.
func (c *consoleClient) GetGlobalServiceByName(name string) (*consoleclient.GlobalServiceFragment, error) {
	result, err := c.client.GetGlobalServiceDeploymentByName(c.ctx, name)
	if consoleerrors.NotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, api.GetErrorResponse(err, "GetGlobalServiceByName")
	}
	if result == nil {
		return nil, nil
	}
	return result.GlobalService, nil
}
