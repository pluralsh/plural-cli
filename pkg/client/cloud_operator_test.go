package client

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/pluralsh/plural-cli/pkg/console"
)

type operatorConsole struct {
	console.ConsoleClient
	ids []string
	err error
}

func (c *operatorConsole) GetDeployToken(id, _ *string) (string, error) {
	c.ids = append(c.ids, *id)
	return "", c.err
}

func TestCloudOperatorUsesReviewedContextAndRequiresConsent(t *testing.T) {
	// The default context and ambient kubeconfig are both intentionally unusable.
	// Stop at the token request so no chart or real cluster is needed.
	for _, exists := range []bool{false, true} {
		t.Run(fmt.Sprintf("existing=%t", exists), func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("KUBECONFIG", filepath.Join(dir, "wrong"))
			t.Setenv("PLURAL_INSTALL_AGENT_CONFIRM_IF_EXISTS", "true")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodGet || req.URL.Path != "/apis/apps/v1/deployments" {
					t.Errorf("unexpected Kubernetes call %s %s", req.Method, req.URL.Path)
					w.WriteHeader(http.StatusForbidden)
					return
				}
				items := ""
				if exists {
					items = `{"spec":{"template":{"spec":{"containers":[{"image":"ghcr.io/pluralsh/deployment-operator:v1"}]}}}}`
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"kind":"DeploymentList","apiVersion":"apps/v1","items":[%s]}`, items)
			}))
			defer server.Close()
			path := filepath.Join(dir, "selected")
			data := fmt.Sprintf(`apiVersion: v1
kind: Config
current-context: wrong
contexts:
- name: reviewed
  context: {cluster: selected}
clusters:
- name: selected
  cluster: {server: %s}
`, server.URL)
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			mock := &operatorConsole{err: errors.New("stop before installation")}
			p := Plural{ConsoleClient: mock}
			err := p.InstallCloudOperator(t.Context(), "mgmt", path, "reviewed", false)
			if exists {
				if !errors.Is(err, console.ErrOperatorExists) || len(mock.ids) != 0 {
					t.Fatalf("expected replacement confirmation before deployment, got %v, %v", err, mock.ids)
				}
				err = p.InstallCloudOperator(t.Context(), "mgmt", path, "reviewed", true)
			}
			if !errors.Is(err, mock.err) || len(mock.ids) != 1 || mock.ids[0] != "mgmt" {
				t.Fatalf("expected a single token request for mgmt, got %v, %v", err, mock.ids)
			}
		})
	}
}
