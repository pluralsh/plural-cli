package up

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	container "cloud.google.com/go/container/apiv1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
	"google.golang.org/api/option"

	"github.com/pluralsh/plural-cli/pkg/manifest"
)

func TestEKSConfig(t *testing.T) {
	m := &manifest.ProjectManifest{Project: "111111111111", Cluster: "mgmt", Region: "us-east-1"}
	for _, account := range []string{m.Project, "222222222222"} {
		t.Run(account, func(t *testing.T) {
			calls := 0
			conf, err := eksConfig(t.Context(), m, func(_ context.Context, name string, args ...string) ([]byte, error) {
				calls++
				require.Equal(t, "aws", name)
				switch calls {
				case 1:
					require.Equal(t, []string{"eks", "describe-cluster", "--region", m.Region, "--name", m.Cluster,
						"--query", "cluster.{arn:arn,endpoint:endpoint,ca:certificateAuthority.data}", "--output", "json"}, args)
					return fmt.Appendf(nil, `{"arn":"arn:aws:eks:us-east-1:%s:cluster/mgmt","endpoint":"https://mgmt.example","ca":"Q0E="}`, account), nil
				default:
					require.Equal(t, []string{"eks", "get-token", "--region", m.Region, "--cluster-name", m.Cluster, "--output", "json"}, args)
					return []byte(`{"status":{"token":"test-token"}}`), nil
				}
			})
			if account != m.Project {
				require.Error(t, err)
				require.Equal(t, 1, calls, "must reject a different account before requesting a token")
				return
			}
			require.NoError(t, err)
			require.Equal(t, 2, calls)
			assert.Equal(t, "https://mgmt.example", conf.Host)
			assert.Equal(t, []byte("CA"), conf.CAData)
			assert.Equal(t, "test-token", conf.BearerToken)
			assert.Nil(t, conf.ExecProvider)
		})
	}
}

func TestGKEConfigTargetsWorkspaceCluster(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v1/projects/work-project/locations/us-central1/clusters/mgmt", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"endpoint":"mgmt.example","masterAuth":{"clusterCaCertificate":"Q0E="}}`)
	}))
	defer server.Close()
	client, err := container.NewClusterManagerRESTClient(t.Context(), option.WithEndpoint(server.URL), option.WithoutAuthentication())
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	source := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "test-token"})
	m := &manifest.ProjectManifest{Project: "work-project", Region: "us-central1", Cluster: "mgmt"}
	conf, err := gkeClusterConfig(t.Context(), m, client, source)
	require.NoError(t, err)
	assert.Equal(t, "https://mgmt.example", conf.Host)
	assert.Equal(t, []byte("CA"), conf.CAData)
	assert.Equal(t, "test-token", conf.BearerToken)
	assert.Nil(t, conf.ExecProvider)
}

func TestAKSConfigUsesWorkspaceSubscriptionAndPreservesCurrentContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kubeconfig")
	ambient := []byte("current-context: other-cluster\n")
	require.NoError(t, os.WriteFile(path, ambient, 0600))
	t.Setenv("KUBECONFIG", path)
	t.Setenv("KUBERNETES_SERVICE_HOST", "runner.example")
	t.Setenv("KUBERNETES_SERVICE_PORT", "443")
	const config = `apiVersion: v1
kind: Config
clusters:
- name: mgmt
  cluster: {server: "https://mgmt.example", certificate-authority-data: Q0E=}
contexts:
- name: mgmt
  context: {cluster: mgmt, user: mgmt}
current-context: mgmt
users:
- name: mgmt
  user:
`
	m := &manifest.ProjectManifest{Project: "mgmt-rg", Cluster: "mgmt", Context: map[string]interface{}{"SubscriptionId": "work-sub"}}
	for _, tc := range []struct {
		name, auth, audience string
	}{
		{"client certificate", "    client-certificate-data: Q0VSVA==\n    client-key-data: S0VZ", ""},
		{"managed Entra", "    auth-provider: {name: azure, config: {apiserver-id: api-id, config-mode: '1'}}", "api-id"},
		{"legacy Entra", "    auth-provider: {name: azure, config: {apiserver-id: api-id}}", "spn:api-id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			conf, err := aksConfig(t.Context(), m, func(_ context.Context, name string, args ...string) ([]byte, error) {
				calls++
				require.Equal(t, "az", name)
				if calls == 1 {
					require.Equal(t, []string{"aks", "get-credentials", "--subscription", "work-sub", "--resource-group", "mgmt-rg",
						"--name", "mgmt", "--file", "-", "--format", "azure"}, args)
					return []byte(config + tc.auth), nil
				}
				require.Equal(t, []string{"account", "get-access-token", "--subscription", "work-sub", "--resource", tc.audience,
					"--query", "accessToken", "--output", "tsv"}, args)
				return []byte("test-token\n"), nil
			})
			require.NoError(t, err)
			assert.Equal(t, "https://mgmt.example", conf.Host)
			assert.Nil(t, conf.ExecProvider)
			assert.Nil(t, conf.AuthProvider)
			if tc.audience == "" {
				require.Equal(t, 1, calls)
				assert.Equal(t, []byte("CERT"), conf.CertData)
			} else {
				require.Equal(t, 2, calls)
				assert.Equal(t, "test-token", conf.BearerToken)
			}
			actual, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, ambient, actual)
		})
	}
	m.Context = nil
	_, err := aksConfig(t.Context(), m, func(context.Context, string, ...string) ([]byte, error) {
		t.Fatal("looked up AKS without a workspace subscription")
		return nil, nil
	})
	require.Error(t, err)
}

func TestCredentialCommandDeadline(t *testing.T) {
	// Use a copy of this test process as a credential helper on every supported OS.
	if os.Getenv("PLURAL_TEST_SLOW_CREDENTIAL") == "1" {
		time.Sleep(10 * time.Second)
		return
	}
	t.Setenv("PLURAL_TEST_SLOW_CREDENTIAL", "1")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := cloudOutput(ctx, os.Args[0], "-test.run=^TestCredentialCommandDeadline$")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(start), 2*time.Second)
	t.Logf("credential command with a 30ms deadline returned in %v", time.Since(start).Round(time.Millisecond))
}

func TestCloudOutputReportsStderr(t *testing.T) {
	// Use a copy of this test process as a failing cloud CLI on every supported OS.
	if os.Getenv("PLURAL_TEST_FAILING_CREDENTIAL") == "1" {
		fmt.Fprintln(os.Stderr, "token has expired")
		os.Exit(3)
	}
	t.Setenv("PLURAL_TEST_FAILING_CREDENTIAL", "1")
	_, err := cloudOutput(t.Context(), os.Args[0], "-test.run=^TestCloudOutputReportsStderr$")
	require.ErrorContains(t, err, "exit status 3: token has expired")
}
