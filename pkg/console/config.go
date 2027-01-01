package console

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/pluralsh/plural-cli/pkg/config"
)

const (
	pluralDir  = ".plural"
	ConfigName = "console.yml"
)

type VersionedConfig struct {
	ApiVersion string  `json:"apiVersion"`
	Kind       string  `json:"kind"`
	Spec       *Config `json:"spec"`
}

type Config struct {
	Url   string `json:"url"`
	Token string `json:"token"`
}

func configFile() string {
	folder, _ := os.UserHomeDir()
	return filepath.Join(folder, pluralDir, ConfigName)
}

func ReadConfig() (conf Config) {
	contents, err := os.ReadFile(configFile())
	if err != nil {
		return
	}

	versioned := &VersionedConfig{Spec: &conf}
	if err = yaml.Unmarshal(contents, versioned); err != nil {
		return Config{}
	}
	return
}

// AccessTokensUrl is the page of the console at url where users create access tokens
func AccessTokensUrl(url string) string {
	return strings.TrimSuffix(NormalizeUrl(url), "/gql") + "/profile/access-tokens"
}

func (conf *Config) Validate() error {
	url, err := url.Parse(conf.Url)
	if err != nil {
		return fmt.Errorf("invalid url: %s", err.Error())
	}

	// the only plain http consoles are the loopback proxies workloads run beside their tools, see consoleScheme
	if url.Scheme != "https" && consoleScheme(url) != "http" {
		return fmt.Errorf("url scheme must be https")
	}

	return nil
}

func (conf *Config) Save() error {
	if err := conf.Validate(); err != nil {
		return err
	}

	versioned := &VersionedConfig{
		ApiVersion: "platform.plural.sh/v1alpha1",
		Kind:       "Console",
		Spec:       conf,
	}
	io, err := yaml.Marshal(versioned)
	if err != nil {
		return err
	}

	return config.WriteSecret(configFile(), io)
}
