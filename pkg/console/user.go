package console

import (
	"fmt"

	"github.com/pluralsh/plural-cli/pkg/api"
	consoleclient "github.com/pluralsh/plural/go/client"
)

func (c *consoleClient) GetUser(email string) (*consoleclient.UserFragment, error) {
	response, err := c.client.GetUser(c.ctx, email)
	if err != nil {
		return nil, api.GetErrorResponse(err, "GetUser")
	}

	return response.User, err
}

// Me is the user the client's token belongs to
func (c *consoleClient) Me() (*consoleclient.Me_Me, error) {
	response, err := c.client.Me(c.ctx)
	if err != nil {
		return nil, api.GetErrorResponse(err, "Me")
	}
	if response == nil || response.Me == nil {
		return nil, fmt.Errorf("the console returned no user for this access token")
	}

	return response.Me, nil
}
