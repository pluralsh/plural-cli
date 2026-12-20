package cd

import (
	"fmt"
	"strings"

	gqlclient "github.com/pluralsh/console/go/client"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

func SaveClusterKubeconfig(cluster *gqlclient.ClusterFragment, token string) error {
	configAccess := clientcmd.NewDefaultPathOptions()
	config, err := startingConfig(configAccess)
	if err != nil {
		return err
	}

	return writeClusterKubeconfig(configAccess, config, cluster, token, cluster.Name)
}

// SaveTempClusterKubeconfig writes a `{cluster}-temp` kubeconfig cluster, user and context reaching cluster through KAS
// with a temporary credential's token, and makes it the current context.  It refuses to replace entries of that name
// which belong to anything but this cluster's temporary credential, and returns the context that was current before.
func SaveTempClusterKubeconfig(cluster *gqlclient.ClusterFragment, token string) (previous string, err error) {
	configAccess := clientcmd.NewDefaultPathOptions()
	config, err := startingConfig(configAccess)
	if err != nil {
		return "", err
	}

	name := cluster.Name + TempContextSuffix
	if err := checkTempEntries(config, cluster, name); err != nil {
		return "", err
	}

	previous = config.CurrentContext
	return previous, writeClusterKubeconfig(configAccess, config, cluster, token, name)
}

// checkTempEntries makes sure any existing kubeconfig entries named name are this cluster's temporary credential ones
func checkTempEntries(config *clientcmdapi.Config, cluster *gqlclient.ClusterFragment, name string) error {
	conflict := func(kind string) error {
		return fmt.Errorf("your kubeconfig already has a %s named %s which isn't this cluster's temporary credential, rename or remove it first", kind, name)
	}

	if c, ok := config.Clusters[name]; ok && (cluster.KasURL == nil || c.Server != *cluster.KasURL) {
		return conflict("cluster")
	}
	if a, ok := config.AuthInfos[name]; ok && !strings.HasPrefix(a.Token, fmt.Sprintf("plrl:%s:", cluster.ID)) {
		return conflict("user")
	}
	if c, ok := config.Contexts[name]; ok && (c.Cluster != name || c.AuthInfo != name) {
		return conflict("context")
	}
	return nil
}

func startingConfig(configAccess clientcmd.ConfigAccess) (*clientcmdapi.Config, error) {
	config, err := configAccess.GetStartingConfig()
	if err != nil {
		return nil, fmt.Errorf("cannot read kubeconfig: %w", err)
	}
	if config == nil {
		config = &clientcmdapi.Config{}
	}
	return config, nil
}

// writeClusterKubeconfig writes a kubeconfig cluster, user and context named name, reaching cluster through KAS with
// token, and makes it the current context.
func writeClusterKubeconfig(configAccess clientcmd.ConfigAccess, config *clientcmdapi.Config, cluster *gqlclient.ClusterFragment, token, name string) error {
	if cluster.KasURL == nil {
		return fmt.Errorf("cluster %s has no KAS url", cluster.Name)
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
