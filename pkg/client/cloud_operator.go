package client

import (
	"context"
	"fmt"

	"helm.sh/helm/v3/pkg/action"
	"k8s.io/cli-runtime/pkg/genericclioptions"

	"github.com/pluralsh/plural-cli/pkg/console"
	"github.com/pluralsh/plural-cli/pkg/kubernetes"
)

// InstallCloudOperator never prompts on stdin. The Kubernetes checks and Helm
// must use the same local kubeconfig and context the user reviewed.
func (p Plural) InstallCloudOperator(ctx context.Context, id, path, kubeContext string, replace bool) error {
	if id == "" || path == "" || kubeContext == "" {
		return fmt.Errorf("a management cluster, kubeconfig and Kubernetes context are required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := p.InitConsoleClient("", ""); err != nil {
		return err
	}
	flags := genericclioptions.NewConfigFlags(true)
	flags.KubeConfig, flags.Context = &path, &kubeContext
	*flags.Namespace = console.OperatorNamespace
	conf, err := flags.ToRESTConfig()
	if err != nil {
		return err
	}
	p.Kube, err = kubernetes.BuildKubeFromConfig(conf)
	if err != nil {
		return err
	}
	config := new(action.Configuration)
	if err := config.Init(flags, console.OperatorNamespace, "", func(string, ...interface{}) {}); err != nil {
		return err
	}
	if !replace {
		exists, err := console.IsAlreadyAgentInstalled(p.GetClient())
		if err != nil {
			return err
		}
		if exists {
			return console.ErrOperatorExists
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	url, token, clusterID, err := p.operatorCredentials(&id, nil)
	if err != nil {
		return err
	}
	return p.installOperator(console.AgentInstaller{Config: config, AllowUpgrade: replace}, url, token, "", "", clusterID)
}
