package console

import (
	console "github.com/pluralsh/console/go/client"
	"github.com/samber/lo"

	"github.com/pluralsh/plural-cli/pkg/api"
)

// AgentRunsClient exposes pagination for the interactive run browser.
type AgentRunsClient interface {
	ListAgentRunsPage(after *string, first int64) (*console.ListAgentRunsMinimal_AgentRuns, error)
	GetAgentRun(id string) (*console.AgentRunMinimalFragment, error)
}

func NewAgentRunsClient(token, url string) AgentRunsClient {
	return newConsoleClient(token, url)
}

func (c *consoleClient) GetAgentRun(id string) (*console.AgentRunMinimalFragment, error) {
	result, err := c.client.GetAgentRunMinimal(c.ctx, id)
	if err != nil {
		return nil, api.GetErrorResponse(err, "GetAgentRun")
	}

	return result.GetAgentRun(), nil
}

func (c *consoleClient) ListAgentRuns(first int64) ([]*console.AgentRunMinimalFragment, error) {
	runs, err := c.ListAgentRunsPage(nil, first)
	if err != nil {
		return nil, err
	}

	return lo.Map(runs.GetEdges(), func(item *console.ListAgentRunsMinimal_AgentRuns_Edges, index int) *console.AgentRunMinimalFragment {
		return item.GetNode()
	}), nil
}

func (c *consoleClient) ListAgentRunsPage(after *string, first int64) (*console.ListAgentRunsMinimal_AgentRuns, error) {
	result, err := c.client.ListAgentRunsMinimal(c.ctx, after, &first, nil, nil)
	if err != nil {
		return nil, api.GetErrorResponse(err, "ListAgentRuns")
	}
	return result.GetAgentRuns(), nil
}
