package scm

import (
	"context"
	"fmt"
	"time"

	"github.com/AlecAivazis/survey/v2"
	"github.com/pluralsh/oauth"
	"github.com/pluralsh/plural-cli/pkg/githubapi"
	"golang.org/x/oauth2"

	"github.com/pluralsh/plural-cli/pkg/utils"
)

type Github struct {
	Client *githubapi.Client
}

func (gh *Github) Init() error {
	flow := &oauth.Flow{
		Host:     oauth.GitHubHost("https://github.com"),
		ClientID: "049b15d353583be950b7",
		Scopes:   []string{"user", "user:email", "repo", "read:org"},
	}
	accessToken, err := flow.DetectFlow()
	if err != nil {
		return err
	}

	ctx := context.Background()
	ts := oauth2.StaticTokenSource(
		&oauth2.Token{AccessToken: accessToken.Token},
	)
	tc := oauth2.NewClient(ctx, ts)
	gh.Client = &githubapi.Client{HTTP: tc}
	return nil
}

func (gh *Github) Setup() (con Context, err error) {
	ctx := context.Background()
	user, err := gh.Client.User(ctx)
	if err != nil {
		return
	}

	emails, err := gh.Client.Emails(ctx)
	if err != nil {
		return
	}

	for _, email := range emails {
		if email.Primary {
			con.email = email.Email
		}
	}

	orgs, err := gh.Client.Organizations(ctx)
	if err != nil {
		return
	}

	orgNames := make([]string, len(orgs), len(orgs)+1)
	for i, o := range orgs {
		orgNames[i] = o.Login
	}
	orgNames = append(orgNames, user.Login)

	org := ""
	prompt := &survey.Select{
		Message: "Select the org for your repo:",
		Options: orgNames,
	}
	if err := survey.AskOne(prompt, &org, survey.WithValidator(survey.Required)); err != nil {
		return Context{}, err
	}

	pub, priv, err := GenerateKeys(false)
	if err != nil {
		return
	}

	owner := org
	if owner == user.Login {
		owner = ""
	}
	repoName, err := repoName()
	if err != nil {
		return
	}
	utils.Highlight("\ncreating github repository %s/%s...\n", org, repoName)
	repo, err := gh.Client.CreateRepository(ctx, owner, repoName)
	if err != nil {
		return
	}

	utils.Highlight("Setting up a read-write deploy key for this repo...\n")
	for i := 0; i < 3; i++ {
		err = gh.Client.CreateKey(ctx, org, repo.Name, pub)
		if err == nil {
			break
		}

		utils.Highlight("encountered an error generating, retrying...")
		time.Sleep(time.Second)
	}

	if err != nil {
		return
	}

	con.pub = pub
	con.priv = priv
	con.username = user.Login
	con.url = repo.SSHURL
	con.repoName = repoName
	return
}

func (gh *Github) StarPluralGitHubRep() error {
	ctx := context.Background()
	starred, err := gh.Client.IsStarred(ctx, "pluralsh", "plural")
	if err != nil {
		return err
	}
	if !starred {
		proceed := false
		prompt := &survey.Confirm{
			Message: "Would you like to show your support for the project with a github star?",
		}
		err := survey.AskOne(prompt, &proceed)
		if err != nil {
			return err
		}
		if proceed {
			err := gh.Client.Star(ctx, "pluralsh", "plural")
			if err != nil {
				return err
			}
			fmt.Println("")
		}
	}
	return nil
}
