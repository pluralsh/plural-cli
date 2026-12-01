// Package kubeconfig pins every `plural devbox` command to one cluster. The rest of the CLI (kubernetes.KubeConfig,
// helm.GetActionConfig) reads KUBECONFIG and otherwise falls back to ~/.kube/config and its current context, which
// can be any cluster. The devbox commands set KUBECONFIG to a single-context file the CLI wrote, and check the
// cluster's identity before writing to it.
package kubeconfig

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"github.com/pluralsh/plural-cli/pkg/config"
)

// FileName is the CLI's own kubeconfig in ~/.plural.
const FileName = "devbox-kubeconfig"

// Path is ~/.plural/devbox-kubeconfig.
func Path() (string, error) {
	return config.PluralDir(FileName)
}

// Pin writes a single-context copy of a kubeconfig to dst (mode 0600) and returns it. src is a kubeconfig path
// ("" uses the default loading rules: KUBECONFIG, then ~/.kube/config). context selects the context ("" uses the
// file's current context). An explicit src or context is required: guessing the cluster isn't safe here.
func Pin(src, context, dst string) error {
	if src == "" && context == "" {
		return errors.New("an existing cluster needs --kubeconfig or --context, so the CLI doesn't guess the cluster from your current context")
	}

	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if src != "" {
		rules = &clientcmd.ClientConfigLoadingRules{ExplicitPath: src}
	}
	raw, err := rules.Load()
	if err != nil {
		return fmt.Errorf("loading kubeconfig: %w", err)
	}
	if context != "" {
		if _, ok := raw.Contexts[context]; !ok {
			return fmt.Errorf("kubeconfig has no context %q", context)
		}
		raw.CurrentContext = context
	}
	if raw.CurrentContext == "" {
		return errors.New("kubeconfig has no current context; pass --context")
	}
	if err := clientcmdapi.MinifyConfig(raw); err != nil {
		return err
	}
	// Inline certificate files, so the copy doesn't depend on paths relative to the original.
	if err := clientcmdapi.FlattenConfig(raw); err != nil {
		return err
	}
	return Write(raw, dst)
}

// Write saves a kubeconfig readable by its owner only.
func Write(cfg *clientcmdapi.Config, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	if err := clientcmd.WriteToFile(*cfg, dst); err != nil {
		return err
	}
	return os.Chmod(dst, 0o600)
}

// helmOverrides are the environment variables Helm's own settings read on top of KUBECONFIG. Any of them could point
// the agent install at a different API server than the one Verify checked.
var helmOverrides = []string{
	"HELM_KUBECONTEXT", "HELM_KUBEAPISERVER", "HELM_KUBETOKEN", "HELM_KUBECAFILE", "HELM_KUBEASUSER",
	"HELM_KUBEASGROUPS", "HELM_KUBEINSECURE_SKIP_TLS_VERIFY", "HELM_KUBETLS_SERVER_NAME",
}

// Use makes path the only kubeconfig the rest of the CLI (client-go and Helm) sees in this process.
func Use(path string) error {
	if path == "" {
		return errors.New("no devbox kubeconfig; run plural devbox up first")
	}
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("devbox kubeconfig %s: %w", path, err)
	}
	for _, env := range helmOverrides {
		if err := os.Unsetenv(env); err != nil {
			return err
		}
	}
	return os.Setenv("KUBECONFIG", path)
}

// Clientset builds a client for the kubeconfig at path.
func Clientset(path string) (kubernetes.Interface, error) {
	conf, err := clientcmd.BuildConfigFromFlags("", path)
	if err != nil {
		return nil, err
	}
	return kubernetes.NewForConfig(conf)
}

// ClusterUID is the kube-system namespace's UID, which identifies a cluster for its lifetime.
func ClusterUID(ctx context.Context, client kubernetes.Interface) (string, error) {
	ns, err := client.CoreV1().Namespaces().Get(ctx, metav1.NamespaceSystem, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("reading the cluster's identity (kube-system namespace): %w", err)
	}
	return string(ns.UID), nil
}

// Verify fails unless the client points at the cluster with the expected kube-system UID. Call it before writing.
func Verify(ctx context.Context, client kubernetes.Interface, expected string) error {
	if expected == "" {
		return errors.New("no cluster identity recorded; run plural devbox up")
	}
	uid, err := ClusterUID(ctx, client)
	if err != nil {
		return err
	}
	if uid != expected {
		return fmt.Errorf("the devbox kubeconfig points at a different cluster (kube-system %s, expected %s); refusing to write to it", uid, expected)
	}
	return nil
}
