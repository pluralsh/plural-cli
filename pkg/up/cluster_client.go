package up

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	container "cloud.google.com/go/container/apiv1"
	"cloud.google.com/go/container/apiv1/containerpb"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/option"
	"k8s.io/client-go/dynamic"
	clientauth "k8s.io/client-go/pkg/apis/clientauthentication/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/pluralsh/plural-cli/pkg/api"
	"github.com/pluralsh/plural-cli/pkg/manifest"
)

// The management cluster may be different from both the current kube context and the
// cluster hosting this process. Use the same cluster identifiers as the Terraform templates.
func (c *Context) clusterClient(ctx context.Context) (dynamic.Interface, error) {
	var conf *rest.Config
	var err error
	switch c.Manifest.Provider {
	case api.ProviderAWS:
		conf, err = eksConfig(ctx, c.Manifest, cloudOutput)
	case api.ProviderGCP:
		conf, err = gkeConfig(ctx, c.Manifest)
	case api.ProviderAzure:
		conf, err = aksConfig(ctx, c.Manifest, cloudOutput)
	default:
		return nil, fmt.Errorf("%w %q", errUnsupportedProvider, c.Manifest.Provider)
	}
	if err != nil {
		return nil, err
	}
	return dynamic.NewForConfig(conf)
}

var errUnsupportedProvider = errors.New("certificate lookup is unavailable for provider")

type cloudCommand func(context.Context, string, ...string) ([]byte, error)

func cloudOutput(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	// A descendant can inherit the output pipe after the CLI has been killed.
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		// Output keeps the CLI's stderr, which is the only place it says what went wrong.
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(bytes.TrimSpace(exit.Stderr)) > 0 {
			return nil, fmt.Errorf("%s %s: %w: %s", name, args[0], err, bytes.TrimSpace(exit.Stderr))
		}
		return nil, fmt.Errorf("%s %s: %w", name, args[0], err)
	}
	return out, nil
}

func eksConfig(ctx context.Context, m *manifest.ProjectManifest, run cloudCommand) (*rest.Config, error) {
	data, err := run(ctx, "aws", "eks", "describe-cluster", "--region", m.Region, "--name", m.Cluster,
		"--query", "cluster.{arn:arn,endpoint:endpoint,ca:certificateAuthority.data}", "--output", "json")
	if err != nil {
		return nil, err
	}
	var cluster struct {
		ARN      string
		Endpoint string
		CA       []byte
	}
	if err := json.Unmarshal(data, &cluster); err != nil {
		return nil, fmt.Errorf("reading EKS cluster details: %w", err)
	}
	id, err := arn.Parse(cluster.ARN)
	if err != nil || id.Service != "eks" || id.AccountID != m.Project || id.Region != m.Region || id.Resource != "cluster/"+m.Cluster {
		return nil, fmt.Errorf("EKS cluster does not match the workspace account, region and name")
	}
	if !strings.HasPrefix(cluster.Endpoint, "https://") || len(cluster.CA) == 0 {
		return nil, fmt.Errorf("EKS cluster has no HTTPS endpoint or CA")
	}
	data, err = run(ctx, "aws", "eks", "get-token", "--region", m.Region, "--cluster-name", m.Cluster, "--output", "json")
	if err != nil {
		return nil, err
	}
	var cred clientauth.ExecCredential
	if err := json.Unmarshal(data, &cred); err != nil || cred.Status == nil || cred.Status.Token == "" {
		return nil, fmt.Errorf("aws eks get-token returned no usable credential")
	}
	return &rest.Config{Host: cluster.Endpoint, TLSClientConfig: rest.TLSClientConfig{CAData: cluster.CA}, BearerToken: cred.Status.Token}, nil
}

func gkeConfig(ctx context.Context, m *manifest.ProjectManifest) (*rest.Config, error) {
	source, err := google.DefaultTokenSource(ctx, append(container.DefaultAuthScopes(), "https://www.googleapis.com/auth/userinfo.email")...)
	if err != nil {
		return nil, err
	}
	client, err := container.NewClusterManagerClient(ctx, option.WithTokenSource(source))
	if err != nil {
		return nil, err
	}
	defer func() { _ = client.Close() }()
	return gkeClusterConfig(ctx, m, client, source)
}

func gkeClusterConfig(ctx context.Context, m *manifest.ProjectManifest, client *container.ClusterManagerClient, source oauth2.TokenSource) (*rest.Config, error) {
	cluster, err := client.GetCluster(ctx, &containerpb.GetClusterRequest{
		Name: fmt.Sprintf("projects/%s/locations/%s/clusters/%s", m.Project, m.Region, m.Cluster),
	})
	if err != nil {
		return nil, err
	}
	ca, err := base64.StdEncoding.DecodeString(cluster.GetMasterAuth().GetClusterCaCertificate())
	if err != nil || len(ca) == 0 || cluster.GetEndpoint() == "" {
		return nil, fmt.Errorf("GKE cluster has no usable endpoint or CA")
	}
	token, err := source.Token()
	if err != nil {
		return nil, err
	}
	return &rest.Config{Host: "https://" + cluster.GetEndpoint(), TLSClientConfig: rest.TLSClientConfig{CAData: ca}, BearerToken: token.AccessToken}, nil
}

func aksConfig(ctx context.Context, m *manifest.ProjectManifest, run cloudCommand) (*rest.Config, error) {
	subscription, _ := m.Context["SubscriptionId"].(string)
	if subscription == "" {
		return nil, fmt.Errorf("Azure subscription is missing from the workspace")
	}
	// The azure format gives us the Entra audience so token acquisition can use ctx.
	// Clusters configured for client certificates already return those inline.
	data, err := run(ctx, "az", "aks", "get-credentials", "--subscription", subscription, "--resource-group", m.Project,
		"--name", m.Cluster, "--file", "-", "--format", "azure")
	if err != nil {
		return nil, err
	}
	conf, err := clientcmd.RESTConfigFromKubeConfig(data)
	if err != nil {
		return nil, fmt.Errorf("reading AKS cluster credentials: %w", err)
	}
	if conf.ExecProvider != nil {
		return nil, fmt.Errorf("AKS returned an unexpected exec credential")
	}
	if conf.AuthProvider == nil {
		return conf, nil
	}
	audience := conf.AuthProvider.Config["apiserver-id"]
	if conf.AuthProvider.Name != "azure" || audience == "" {
		return nil, fmt.Errorf("AKS returned an unknown authentication provider or audience")
	}
	if conf.AuthProvider.Config["config-mode"] != "1" {
		// Legacy (unmanaged) Entra clusters expect the spn: audience.
		audience = "spn:" + audience
	}
	data, err = run(ctx, "az", "account", "get-access-token", "--subscription", subscription, "--resource", audience,
		"--query", "accessToken", "--output", "tsv")
	if err != nil {
		return nil, err
	}
	conf.AuthProvider = nil
	conf.BearerToken = strings.TrimSpace(string(data))
	if conf.BearerToken == "" {
		return nil, fmt.Errorf("Azure returned an empty access token")
	}
	return conf, nil
}
