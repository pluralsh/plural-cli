package console

import (
	"fmt"

	consoleclient "github.com/pluralsh/console/go/client"

	"github.com/pluralsh/plural-cli/pkg/api"
	consoleerrors "github.com/pluralsh/plural-cli/pkg/console/errors"
)

// The calls `plural devbox` needs to set a device up: its project, the project's substrate global service and the
// clusters sharing it.

func (c *consoleClient) CreateProject(attributes consoleclient.ProjectAttributes) (*consoleclient.ProjectFragment, error) {
	result, err := c.client.CreateProject(c.ctx, attributes)
	if err != nil {
		return nil, api.GetErrorResponse(err, "CreateProject")
	}
	if result == nil || result.CreateProject == nil {
		return nil, fmt.Errorf("the result from CreateProject is null")
	}
	return result.CreateProject, nil
}

func (c *consoleClient) DeleteProject(id string) error {
	if _, err := c.client.DeleteProject(c.ctx, id); err != nil {
		return api.GetErrorResponse(err, "DeleteProject")
	}
	return nil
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

func (c *consoleClient) CreateGlobalService(attributes consoleclient.GlobalServiceAttributes) (*consoleclient.GlobalServiceFragment, error) {
	result, err := c.client.CreateGlobalService(c.ctx, attributes)
	if err != nil {
		return nil, api.GetErrorResponse(err, "CreateGlobalService")
	}
	if result == nil || result.CreateGlobalService == nil {
		return nil, fmt.Errorf("the result from CreateGlobalService is null")
	}
	return result.CreateGlobalService, nil
}

func (c *consoleClient) DeleteGlobalService(id string) error {
	if _, err := c.client.DeleteGlobalService(c.ctx, id); err != nil {
		return api.GetErrorResponse(err, "DeleteGlobalService")
	}
	return nil
}

// ListProjectClusters lists the clusters in a project carrying every given tag.
func (c *consoleClient) ListProjectClusters(projectID string, tags map[string]string) ([]*consoleclient.ClusterFragment, error) {
	var query *consoleclient.TagQuery
	if len(tags) > 0 {
		query = &consoleclient.TagQuery{Op: consoleclient.ConjunctionAnd}
		for name, value := range tags {
			query.Tags = append(query.Tags, &consoleclient.TagInput{Name: name, Value: value})
		}
	}

	var clusters []*consoleclient.ClusterFragment
	var after *string
	for {
		result, err := c.client.ListClustersWithParameters(c.ctx, after, new(int64(100)), nil, nil, &projectID, query)
		if err != nil {
			return nil, api.GetErrorResponse(err, "ListProjectClusters")
		}
		if result == nil || result.Clusters == nil {
			return clusters, nil
		}
		for _, edge := range result.Clusters.Edges {
			if edge != nil && edge.Node != nil {
				clusters = append(clusters, edge.Node)
			}
		}
		if !result.Clusters.PageInfo.HasNextPage {
			return clusters, nil
		}
		after = result.Clusters.PageInfo.EndCursor
	}
}
