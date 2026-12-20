package cd

import (
	"fmt"

	gqlclient "github.com/pluralsh/console/go/client"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

func SaveClusterKubeconfig(cluster *gqlclient.ClusterFragment, token string) error {
	return SaveClusterKubeconfigAs(cluster, token, cluster.Name)
}

// SaveClusterKubeconfigAs writes a kubeconfig cluster, user and context named name, reaching cluster through KAS with token,
// and makes it the current context.
func SaveClusterKubeconfigAs(cluster *gqlclient.ClusterFragment, token, name string) error {
	configAccess := clientcmd.NewDefaultPathOptions()
	config, err := configAccess.GetStartingConfig()
	if err != nil {
		return fmt.Errorf("cannot read kubeconfig: %w", err)
	}
	if config == nil {
		config = &clientcmdapi.Config{}
	}

	// TODO: We should additionally set CertificateAuthority for Cluster.
	configCluster := clientcmdapi.NewCluster()
	configCluster.Server = *cluster.KasURL
	if config.Clusters == nil {
		config.Clusters = make(map[string]*clientcmdapi.Cluster)
	}
	config.Clusters[name] = configCluster

	configAuthInfo := clientcmdapi.NewAuthInfo()
	configAuthInfo.Token = fmt.Sprintf("plrl:%s:%s", cluster.ID, token)
	if config.AuthInfos == nil {
		config.AuthInfos = make(map[string]*clientcmdapi.AuthInfo)
	}
	config.AuthInfos[name] = configAuthInfo

	configContext := clientcmdapi.NewContext()
	configContext.Cluster = name
	configContext.AuthInfo = name
	if config.Contexts == nil {
		config.Contexts = make(map[string]*clientcmdapi.Context)
	}
	config.Contexts[name] = configContext

	config.CurrentContext = name

	if err := clientcmd.ModifyConfig(configAccess, *config, true); err != nil {
		return err
	}

	fmt.Printf("set your kubectl context to %s\n", name)
	return nil
}
