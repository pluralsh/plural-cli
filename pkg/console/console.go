package console

import (
	"context"
	"fmt"
	"net"
	"net/http"
	neturl "net/url"
	"time"

	consoleclient "github.com/pluralsh/console/go/client"
	clierrors "github.com/pluralsh/plural-cli/pkg/utils/errors"
)

type consoleClient struct {
	ctx    context.Context
	client consoleclient.ConsoleClient
	url    string
	extUrl string
	token  string
}

type WorkbenchJob struct {
	ID          string `json:"id"`
	Prompt      string `json:"prompt"`
	Status      string `json:"status"`
	WorkbenchID string `json:"workbench_id"`
	InsertedAt  string `json:"inserted_at"`
	UpdatedAt   string `json:"updated_at"`
}

type ConsoleClient interface {
	Url() string
	ExtUrl() string
	Token() string
	AgentUrl(id string) (string, error)
	ListClusters() (*consoleclient.ListClusters, error)
	GetProject(name string) (*consoleclient.ProjectFragment, error)
	ListProjects() ([]*consoleclient.ProjectFragment, error)
	GetGlobalServiceByName(name string) (*consoleclient.GlobalServiceFragment, error)
	GetCluster(clusterId, clusterName *string) (*consoleclient.ClusterFragment, error)
	GetDeployToken(clusterId, clusterName *string) (string, error)
	UpdateCluster(id string, attr consoleclient.ClusterUpdateAttributes) (*consoleclient.UpdateCluster, error)
	DeleteCluster(id string) error
	DetachCluster(id string) error
	ListClusterServices(clusterId, handle *string) ([]*consoleclient.ServiceDeploymentEdgeFragment, error)
	CreateRepository(url string, privateKey, passphrase, username, password *string) (*consoleclient.CreateGitRepository, error)
	GetRepository(id string) (*consoleclient.GetGitRepository, error)
	ListRepositories() (*consoleclient.ListGitRepositories, error)
	UpdateRepository(id string, attrs consoleclient.GitAttributes) (*consoleclient.UpdateGitRepository, error)
	CreateClusterService(clusterId, clusterName *string, attr consoleclient.ServiceDeploymentAttributes) (*consoleclient.ServiceDeploymentExtended, error)
	UpdateClusterService(serviceId, serviceName, clusterName *string, attributes consoleclient.ServiceUpdateAttributes) (*consoleclient.ServiceDeploymentExtended, error)
	CloneService(clusterId string, serviceId, serviceName, clusterName *string, attributes consoleclient.ServiceCloneAttributes) (*consoleclient.ServiceDeploymentFragment, error)
	GetClusterService(serviceId, serviceName, clusterName *string) (*consoleclient.ServiceDeploymentExtended, error)
	DeleteClusterService(serviceId string) (*consoleclient.DeleteServiceDeployment, error)
	ListProviders() (*consoleclient.ListProviders, error)
	GetProvider(id string) (*consoleclient.ClusterProviderFragment, error)
	CreateProviderCredentials(name string, attr consoleclient.ProviderCredentialAttributes) (*consoleclient.CreateProviderCredential, error)
	DeleteProviderCredentials(id string) (*consoleclient.DeleteProviderCredential, error)
	SavePipeline(name string, attrs consoleclient.PipelineAttributes) (*consoleclient.PipelineFragmentMinimal, error)
	ListPipelines() (*consoleclient.GetPipelines, error)
	GetPipeline(id string) (*consoleclient.PipelineFragment, error)
	CreatePipelineContext(id string, attrs consoleclient.PipelineContextAttributes) (*consoleclient.PipelineContextFragment, error)
	GetPipelineContext(id string) (*consoleclient.PipelineContextFragment, error)
	CreateCluster(attributes consoleclient.ClusterAttributes) (*consoleclient.CreateCluster, error)
	CreateProvider(attr consoleclient.ClusterProviderAttributes) (*consoleclient.CreateClusterProvider, error)
	MyCluster() (*consoleclient.MyCluster, error)
	SaveServiceContext(name string, attributes consoleclient.ServiceContextAttributes) (*consoleclient.ServiceContextFragment, error)
	GetServiceContext(name string) (*consoleclient.ServiceContextFragment, error)
	KickClusterService(serviceId, serviceName, clusterName *string) (*consoleclient.ServiceDeploymentExtended, error)
	ListNotificationSinks(after *string, first *int64) (*consoleclient.ListNotificationSinks_NotificationSinks, error)
	GetNotificationSink(id string) (*consoleclient.NotificationSinkFragment, error)
	CreateNotificationSinks(attr consoleclient.NotificationSinkAttributes) (*consoleclient.NotificationSinkFragment, error)
	UpdateDeploymentSettings(attr consoleclient.DeploymentSettingsAttributes) (*consoleclient.UpdateDeploymentSettings, error)
	GetGlobalSettings() (*consoleclient.DeploymentSettingsFragment, error)
	GetGlobalSettingsMinimal() (*consoleclient.DeploymentSettingsFragment, error)
	GetAgentRun(id string) (*consoleclient.AgentRunMinimalFragment, error)
	ListAgentRuns(first int64) ([]*consoleclient.AgentRunMinimalFragment, error)
	ListStackRuns(stackID string) (*consoleclient.ListStackRuns, error)
	CreatePullRequest(id string, branch, context *string) (*consoleclient.PullRequestFragment, error)
	CreateWorkbenchPRFollowup(url, prompt string) (string, error)
	EnqueueWorkbenchPRFollowup(url, prompt string, deferBy time.Duration) (*consoleclient.EnqueueWorkbenchPrFollowup_EnqueueWorkbenchPrFollowup, error)
	ListWorkbenches(after *string, first *int64, query *string) (*consoleclient.ListWorkbenches_Workbenches, error)
	GetWorkbench(id string) (*consoleclient.WorkbenchFragment, error)
	ListWorkbenchJobs(workbenchID string, page, perPage int) ([]WorkbenchJob, error)
	CreateQueuedPrompt(jobID, prompt string, dequeueAt time.Time) (*consoleclient.QueuedPromptFragment, error)
	GetPrAutomationByName(name string) (*consoleclient.PrAutomationFragment, error)
	ListPrAutomations() (*consoleclient.ListPrAutomations, error)
	GetPrAutomation(id string) (*consoleclient.PrAutomationFragment, error)
	CreateBootstrapToken(attributes consoleclient.BootstrapTokenAttributes) (string, error)
	CreateClusterRegistration(attributes consoleclient.ClusterRegistrationCreateAttributes) (*consoleclient.ClusterRegistrationFragment, error)
	IsClusterRegistrationComplete(machineID string) (bool, *consoleclient.ClusterRegistrationFragment)
	GetUser(email string) (*consoleclient.UserFragment, error)
	ListStacks() (*consoleclient.ListInfrastructureStacks, error)
	GetStack(id string) (*consoleclient.InfrastructureStackFragment, error)
}

type authedTransport struct {
	token   string
	wrapped http.RoundTripper
}

func (t *authedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req.Header.Set("Authorization", "Token "+t.token)
	return t.wrapped.RoundTrip(req)
}

func NewConsoleClient(token, url string) (ConsoleClient, error) {
	return newConsoleClient(token, url), nil
}

func newConsoleClient(token, url string) *consoleClient {
	httpClient := http.Client{
		Transport: &authedTransport{
			token:   token,
			wrapped: http.DefaultTransport,
		},
	}

	return &consoleClient{
		url:    NormalizeUrl(url),
		extUrl: NormalizeExtUrl(url),
		token:  token,
		client: consoleclient.NewClient(&httpClient, NormalizeUrl(url), nil, clierrors.ConsoleGraphQLInterceptor, consoleclient.PersistedQueryInterceptor),
		ctx:    context.Background(),
	}
}

func NormalizeExtUrl(url string) string {
	parsed, err := neturl.Parse(url)
	if err != nil {
		panic(err)
	}

	// Trying to parse a hostname and path without a scheme is invalid but may not necessarily return an error,
	// due to parsing ambiguities.
	// The following block was added to support URLs without scheme set as we change it to HTTPS anyway.
	if parsed.Scheme == "" && parsed.Host == "" {
		if parsed, err = neturl.Parse("//" + url); err != nil {
			panic(err)
		}
	}

	return fmt.Sprintf("%s://%s/ext/gql", consoleScheme(parsed), parsed.Host)
}

func NormalizeUrl(url string) string {
	parsed, err := neturl.Parse(url)
	if err != nil {
		panic(err)
	}

	// Trying to parse a hostname and path without a scheme is invalid but may not necessarily return an error,
	// due to parsing ambiguities.
	// The following block was added to support URLs without scheme set as we change it to HTTPS anyway.
	if parsed.Scheme == "" && parsed.Host == "" {
		if parsed, err = neturl.Parse("//" + url); err != nil {
			panic(err)
		}
	}

	return fmt.Sprintf("%s://%s/gql", consoleScheme(parsed), parsed.Host)
}

// consoleScheme is https for every console, since the console is always served over TLS, except one on the loopback
// interface.  Those are the proxies workloads run beside their tools, which attach short lived credentials to requests
// on their way to the real console, and can't serve TLS with a certificate the tools would trust.
func consoleScheme(parsed *neturl.URL) string {
	if parsed.Scheme != "http" {
		return "https"
	}

	host := parsed.Hostname()
	if host == "localhost" {
		return "http"
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return "http"
	}
	return "https"
}

func (c *consoleClient) Url() string {
	return c.url
}

func (c *consoleClient) ExtUrl() string {
	return c.extUrl
}

func (c *consoleClient) Token() string {
	return c.token
}
