package kubeconfig_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"github.com/pluralsh/plural-cli/pkg/devbox/kubeconfig"
)

// twoClusters is a kubeconfig whose current context is a "live" cluster the devbox commands must never pick.
func twoClusters(t *testing.T) string {
	t.Helper()
	cfg := clientcmdapi.NewConfig()
	cfg.Clusters["live"] = &clientcmdapi.Cluster{Server: "https://live.example.com"}
	cfg.Clusters["device"] = &clientcmdapi.Cluster{Server: "https://127.0.0.1:6443", CertificateAuthorityData: []byte("ca")}
	cfg.AuthInfos["live"] = &clientcmdapi.AuthInfo{Token: "live-token"}
	cfg.AuthInfos["device"] = &clientcmdapi.AuthInfo{Token: "device-token"}
	cfg.Contexts["live"] = &clientcmdapi.Context{Cluster: "live", AuthInfo: "live"}
	cfg.Contexts["device"] = &clientcmdapi.Context{Cluster: "device", AuthInfo: "device"}
	cfg.CurrentContext = "live"

	path := filepath.Join(t.TempDir(), "config")
	require.NoError(t, clientcmd.WriteToFile(*cfg, path))
	return path
}

func TestPinKeepsOnlyTheChosenContext(t *testing.T) {
	src := twoClusters(t)
	dst := filepath.Join(t.TempDir(), "devbox-kubeconfig")
	require.NoError(t, kubeconfig.Pin(src, "device", dst))

	info, err := os.Stat(dst)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	pinned, err := clientcmd.LoadFromFile(dst)
	require.NoError(t, err)
	assert.Equal(t, "device", pinned.CurrentContext)
	assert.Len(t, pinned.Contexts, 1)
	assert.Len(t, pinned.Clusters, 1)
	assert.Len(t, pinned.AuthInfos, 1)
	assert.Equal(t, "https://127.0.0.1:6443", pinned.Clusters["device"].Server)
}

func TestPinRequiresAnExplicitTarget(t *testing.T) {
	err := kubeconfig.Pin("", "", filepath.Join(t.TempDir(), "x"))
	assert.ErrorContains(t, err, "needs --kubeconfig or --context")
}

func TestPinRejectsUnknownContext(t *testing.T) {
	err := kubeconfig.Pin(twoClusters(t), "nope", filepath.Join(t.TempDir(), "x"))
	assert.ErrorContains(t, err, `no context "nope"`)
}

func TestUse(t *testing.T) {
	t.Setenv("KUBECONFIG", "/somewhere/else")
	assert.Error(t, kubeconfig.Use(""))
	assert.Error(t, kubeconfig.Use(filepath.Join(t.TempDir(), "missing")))

	t.Setenv("HELM_KUBEAPISERVER", "https://live.example.com")
	t.Setenv("HELM_KUBECONTEXT", "live")
	path := twoClusters(t)
	require.NoError(t, kubeconfig.Use(path))
	assert.Equal(t, path, os.Getenv("KUBECONFIG"))
	_, set := os.LookupEnv("HELM_KUBEAPISERVER")
	assert.False(t, set, "Helm overrides could point the install at another cluster")
	_, set = os.LookupEnv("HELM_KUBECONTEXT")
	assert.False(t, set)
}

func TestVerify(t *testing.T) {
	client := fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kube-system", UID: types.UID("uid-1")}})
	ctx := context.Background()

	uid, err := kubeconfig.ClusterUID(ctx, client)
	require.NoError(t, err)
	assert.Equal(t, "uid-1", uid)

	assert.NoError(t, kubeconfig.Verify(ctx, client, "uid-1"))
	assert.ErrorContains(t, kubeconfig.Verify(ctx, client, "uid-2"), "different cluster")
	assert.ErrorContains(t, kubeconfig.Verify(ctx, client, ""), "no cluster identity")
}
