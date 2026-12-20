package cd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	gqlclient "github.com/pluralsh/console/go/client"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

func kubeconfigFile(t *testing.T, config *clientcmdapi.Config) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config")
	if err := clientcmd.WriteToFile(*config, path); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", path)
	return path
}

func testCluster() *gqlclient.ClusterFragment {
	kas := "https://kas.example.com"
	return &gqlclient.ClusterFragment{ID: "cluster-1", Name: "prod", KasURL: &kas}
}

func TestSaveTempClusterKubeconfig(t *testing.T) {
	t.Run("writes a temp context and returns the previous one", func(t *testing.T) {
		config := clientcmdapi.NewConfig()
		config.Clusters["staging"] = &clientcmdapi.Cluster{Server: "https://staging"}
		config.AuthInfos["staging"] = &clientcmdapi.AuthInfo{Token: "x"}
		config.Contexts["staging"] = &clientcmdapi.Context{Cluster: "staging", AuthInfo: "staging"}
		config.CurrentContext = "staging"
		path := kubeconfigFile(t, config)

		previous, err := SaveTempClusterKubeconfig(testCluster(), "jwt")
		if err != nil {
			t.Fatal(err)
		}
		if previous != "staging" {
			t.Fatalf("expected the previous context to be staging, got %q", previous)
		}

		written, err := clientcmd.LoadFromFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if written.CurrentContext != "prod-temp" || written.AuthInfos["prod-temp"].Token != "plrl:cluster-1:jwt" {
			t.Fatalf("unexpected kubeconfig: %+v", written)
		}
		if written.Contexts["staging"] == nil {
			t.Fatal("the previous context was removed")
		}

		// writing it again, eg with a newer credential, replaces this cluster's own entries
		if _, err := SaveTempClusterKubeconfig(testCluster(), "jwt2"); err != nil {
			t.Fatal(err)
		}
	})

	conflicts := map[string]func(*clientcmdapi.Config){
		"cluster": func(c *clientcmdapi.Config) {
			c.Clusters["prod-temp"] = &clientcmdapi.Cluster{Server: "https://elsewhere"}
		},
		"user": func(c *clientcmdapi.Config) {
			c.AuthInfos["prod-temp"] = &clientcmdapi.AuthInfo{Token: "plrl:cluster-2:jwt"}
		},
		"context": func(c *clientcmdapi.Config) {
			c.Contexts["prod-temp"] = &clientcmdapi.Context{Cluster: "other", AuthInfo: "other"}
		},
	}
	for kind, setup := range conflicts {
		t.Run("refuses to replace another "+kind, func(t *testing.T) {
			config := clientcmdapi.NewConfig()
			setup(config)
			path := kubeconfigFile(t, config)
			before, _ := os.ReadFile(path)

			_, err := SaveTempClusterKubeconfig(testCluster(), "jwt")
			if err == nil || !strings.Contains(err.Error(), "a "+kind+" named prod-temp") {
				t.Fatalf("expected a %s conflict, got %v", kind, err)
			}

			after, _ := os.ReadFile(path)
			if string(before) != string(after) {
				t.Fatal("the kubeconfig was modified")
			}
		})
	}
}
