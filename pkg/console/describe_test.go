package console_test

import (
	"testing"

	gqlclient "github.com/pluralsh/console/go/client"
	"github.com/pluralsh/plural-cli/pkg/console"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDescribeServiceWithoutGit(t *testing.T) {
	service := &gqlclient.ServiceDeploymentExtended{
		Name:     "api",
		Revision: &gqlclient.RevisionFragment{ID: "rev-1"},
	}

	out, err := console.DescribeService(service)
	require.NoError(t, err)
	assert.Regexp(t, `(?m)^Git:[ \t]+<none>$`, out)
	assert.NotContains(t, out, "Ref:")
	assert.NotContains(t, out, "Folder:")
	assert.Contains(t, out, "rev-1")
}

func TestDescribeServiceWithGit(t *testing.T) {
	service := &gqlclient.ServiceDeploymentExtended{
		Git: &gqlclient.GitRefFragment{Ref: "main", Folder: "services/api"},
	}

	out, err := console.DescribeService(service)
	require.NoError(t, err)
	assert.Regexp(t, `Ref:[ \t]+main`, out)
	assert.Regexp(t, `Folder:[ \t]+services/api`, out)
}
