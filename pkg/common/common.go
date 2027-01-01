package common

import (
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	"github.com/urfave/cli"

	"github.com/pluralsh/plural-cli/pkg/api"
	"github.com/pluralsh/plural-cli/pkg/config"
	"github.com/pluralsh/plural-cli/pkg/crypto"
	"github.com/pluralsh/plural-cli/pkg/provider"
	providerapi "github.com/pluralsh/plural-cli/pkg/provider/api"
	"github.com/pluralsh/plural-cli/pkg/utils"
	"github.com/pluralsh/plural-cli/pkg/utils/pathing"

	"github.com/pluralsh/plural-cli/pkg/utils/git"
)

var (
	loggedIn = false

	// replaced in tests
	readToken = utils.ReadPwd
)

func HandleLogin(c *cli.Context) error {
	if loggedIn {
		return nil
	}
	err := login(c)
	loggedIn = err == nil
	return err
}

func login(c *cli.Context) error {
	if config.Exists() {
		conf := config.Read()
		if Affirm(fmt.Sprintf("It looks like your current Plural user is %s, use this profile?", conf.Email), "PLURAL_LOGIN_AFFIRM_CURRENT_USER") {
			return postLogin(&conf, c, false)
		}
	}

	conf := &config.Config{Endpoint: c.String("endpoint")}
	token, err := PromptAccessToken("Plural", conf.BaseUrl()+"/profile/tokens")
	if err != nil {
		return err
	}

	conf.Token = token
	conf.ReportErrors = Affirm("Would you be willing to report any errors to Plural to help with debugging?", "PLURAL_LOGIN_AFFIRM_REPORT_ERRORS")
	return postLogin(conf, c, true)
}

// PromptAccessToken asks for an access token of app, telling the user where they can create one
func PromptAccessToken(app, tokensUrl string) (string, error) {
	fmt.Printf("Create an access token at %s and copy it here to log in\n", tokensUrl)

	token, err := readToken(fmt.Sprintf("Enter your %s access token: ", app))
	fmt.Println()
	if err != nil {
		return "", fmt.Errorf("could not read your access token, run this in an interactive terminal: %w", err)
	}
	if token == "" {
		return "", fmt.Errorf("an access token is required to log in, create one at %s", tokensUrl)
	}
	return token, nil
}

// postLogin checks the credentials in conf and makes them the current ones, saving them if they're new
func postLogin(conf *config.Config, c *cli.Context, isNew bool) error {
	client := api.FromConfig(conf)
	me, err := client.Me()
	if err != nil {
		return api.GetErrorResponse(err, "Me")
	}

	conf.Email = me.Email
	fmt.Printf("\nLogged in as %s!\n", me.Email)
	if isNew {
		if err := conf.Flush(); err != nil {
			return err
		}
	}

	saEmail := c.String("service-account")
	if saEmail != "" {
		jwt, email, err := client.ImpersonateServiceAccount(saEmail)
		if err != nil {
			return api.GetErrorResponse(err, "ImpersonateServiceAccount")
		}

		conf.Email = email
		conf.Token = jwt
		fmt.Printf("Assumed service account %s\n", saEmail)

		// only `plural login` switches the saved profile to the service account, which takes a token of its own.
		// Anything else impersonates it just for this run, in memory.
		if c.Command.Name == "login" {
			token, err := api.FromConfig(conf).CreateAccessToken()
			if err != nil {
				return api.GetErrorResponse(err, "CreateAccessToken")
			}
			conf.Token = token
			if err := conf.Flush(); err != nil {
				return err
			}
		}
	}

	config.SetConfig(conf)
	return nil
}

func Preflights(c *cli.Context) error {
	_, err := RunPreflights(c)
	return err
}

func RunPreflights(c *cli.Context) (providerapi.Provider, error) {
	provider.SetCloudFlag(c.Bool("cloud"))
	provider.SetDryrunFlag(c.Bool("dry-run"))

	prov, err := provider.GetProvider()
	if err != nil {
		return prov, err
	}

	if c.Bool("dry-run") {
		return prov, nil
	}

	for _, pre := range prov.Preflights() {
		if err := pre.Validate(); err != nil {
			return prov, err
		}
	}

	return prov, nil
}

func HandleClone(c *cli.Context) error {
	url := c.Args().Get(0)
	cmd := exec.Command("git", "clone", url)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return err
	}

	repo := git.RepoName(url)
	_ = os.Chdir(repo)
	if err := CryptoInit(c); err != nil {
		return err
	}

	if err := HandleUnlock(c); err != nil {
		return err
	}

	utils.Success("Your repo has been cloned and decrypted, cd %s to start working\n", repo)
	return nil
}

func HandleImport(c *cli.Context) error {
	dir, err := filepath.Abs(c.Args().Get(0))
	if err != nil {
		return err
	}

	conf := config.Import(pathing.SanitizeFilepath(filepath.Join(dir, "config.yml")))
	if err := conf.Flush(); err != nil {
		return err
	}

	if err := CryptoInit(c); err != nil {
		return err
	}

	data, err := os.ReadFile(pathing.SanitizeFilepath(filepath.Join(dir, "key")))
	if err != nil {
		return err
	}

	key, err := crypto.Import(data)
	if err != nil {
		return err
	}
	if err := key.Flush(); err != nil {
		return err
	}

	utils.Success("Workspace properly imported\n")
	return nil
}

func IsUUIDv4(input string) bool {
	_, err := uuid.Parse(input)
	return err == nil
}

func GetIdAndName(input string) (id, name *string) {
	switch {
	case strings.HasPrefix(input, "@"):
		h := strings.Trim(input, "@")
		name = &h
	case IsUUIDv4(input):
		id = &input
	default:
		name = &input
	}
	return
}

func GetHostnameFromURL(u string) string {
	parsed, err := url.Parse(u)
	if err != nil {
		return ""
	}
	if parsed.Scheme == "" && parsed.Host == "" {
		if parsed, err = url.Parse("//" + u); err != nil {
			return ""
		}
	}
	hostname := parsed.Hostname()
	return hostname
}
