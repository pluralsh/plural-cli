package scm

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/AlecAivazis/survey/v2"
	"github.com/google/go-github/v45/github"
	"github.com/pluralsh/oauth"
	"golang.org/x/oauth2"

	"github.com/pluralsh/plural-cli/pkg/utils"
)

type Github struct {
	Client *github.Client
}

const githubDeviceURL = "https://github.com/login/device"

func githubLoginFlow(out io.Writer, open func(string) error) *oauth.Flow {
	return &oauth.Flow{
		Host:     oauth.GitHubHost("https://github.com"),
		ClientID: "049b15d353583be950b7",
		Scopes:   []string{"user", "user:email", "repo", "read:org"},
		Stdout:   out,
		BrowseURL: func(link string) error {
			// Only the device flow can continue without a browser on this host.
			if link != githubDeviceURL {
				return open(link)
			}
			// Some launchers report success even when the browser fails to start.
			fmt.Fprintf(out, "\nIf the browser doesn't open, visit %s and enter the code above.\n", link)
			if err := open(link); err != nil {
				fmt.Fprintln(out, "Could not open the browser automatically. Use the link above.")
			}
			fmt.Fprintln(out, "Waiting for GitHub approval…")
			return nil
		},
	}
}

func (gh *Github) Init() error {
	flow := githubLoginFlow(os.Stdout, openGitHubURL)
	accessToken, err := flow.DetectFlow()
	if err != nil {
		return err
	}

	ctx := context.Background()
	ts := oauth2.StaticTokenSource(
		&oauth2.Token{AccessToken: accessToken.Token},
	)
	tc := oauth2.NewClient(ctx, ts)
	gh.Client = github.NewClient(tc)
	return nil
}

func (gh *Github) Setup() (con Context, err error) {
	ctx := context.Background()
	user, _, err := gh.Client.Users.Get(ctx, "")
	if err != nil {
		return
	}

	emails, _, err := gh.Client.Users.ListEmails(ctx, &github.ListOptions{PerPage: 10})
	if err != nil {
		return
	}

	for _, email := range emails {
		if *email.Primary {
			con.email = *email.Email
		}
	}

	orgs, _, err := gh.Client.Organizations.List(ctx, "", &github.ListOptions{PerPage: 10})
	if err != nil {
		return
	}

	orgNames := make([]string, len(orgs), len(orgs)+1)
	for i, o := range orgs {
		orgNames[i] = *o.Login
	}
	orgNames = append(orgNames, *user.Login)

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
	if owner == *user.Login {
		owner = ""
	}
	repoName, err := repoName()
	if err != nil {
		return
	}
	utils.Highlight("\ncreating github repository %s/%s...\n", org, repoName)
	repo, _, err := gh.Client.Repositories.Create(ctx, owner, &github.Repository{
		Name:     github.String(repoName),
		Private:  github.Bool(true),
		AutoInit: github.Bool(true),
	})
	if err != nil {
		return
	}

	utils.Highlight("Setting up a read-write deploy key for this repo...\n")
	for i := 0; i < 3; i++ {
		_, _, err = gh.Client.Repositories.CreateKey(ctx, org, *repo.Name, &github.Key{
			Key:      github.String(pub),
			Title:    github.String("plural key"),
			ReadOnly: github.Bool(false),
		})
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
	con.username = *user.Login
	con.url = *repo.SSHURL
	con.repoName = repoName
	return
}

func (gh *Github) StarPluralGitHubRep() error {
	ctx := context.Background()
	starred, _, err := gh.Client.Activity.IsStarred(ctx, "pluralsh", "plural")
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
			_, err := gh.Client.Activity.Star(ctx, "pluralsh", "plural")
			if err != nil {
				return err
			}
			fmt.Println("")
		}
	}
	return nil
}
