package console

import (
	"fmt"

	"github.com/pluralsh/plural-cli/pkg/api"
	consoleclient "github.com/pluralsh/plural/go/client"
)

func (c *consoleClient) CreatePullRequest(id string, branch, context *string) (*consoleclient.PullRequestFragment, error) {
	result, err := c.client.CreatePullRequest(c.ctx, id, nil, branch, context)
	if err != nil {
		return nil, api.GetErrorResponse(err, "CreatePullRequest")
	}

	return result.CreatePullRequest, nil
}

func (c *consoleClient) GetPrAutomationByName(name string) (*consoleclient.PrAutomationFragment, error) {
	result, err := c.client.GetPrAutomationByName(c.ctx, name)
	if err != nil {
		return nil, api.GetErrorResponse(err, "GetPrAutomationByName")
	}

	if result.PrAutomation == nil {
		return nil, fmt.Errorf("pr automation %s not found", name)
	}

	return result.PrAutomation, nil
}
