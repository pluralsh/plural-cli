package wkspace

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/pluralsh/plural-cli/pkg/executor"
	"github.com/pluralsh/plural-cli/pkg/utils"
)

func Preflight(dryRun, ignorePreflights bool) (bool, error) {
	return checkWorkspace(context.Background(), dryRun, ignorePreflights, os.Stdout)
}

// CheckWorkspace runs the same checks without writing over a full-screen UI.
// Outside a work tree, interactive setup can offer to create a repository.
func CheckWorkspace(ctx context.Context, dryRun, ignorePreflights bool) error {
	inRepo, err := checkWorkspace(ctx, dryRun, ignorePreflights, io.Discard)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !inRepo && !dryRun {
		return nil
	}
	return err
}

func checkWorkspace(ctx context.Context, dryRun, ignorePreflights bool, out io.Writer) (bool, error) {
	requirements := []string{"terraform", "git"}
	if dryRun {
		requirements = []string{"git"}
	}

	fmt.Fprintf(out, "Checking required CLI dependencies: %s\n", strings.Join(requirements, ", "))
	for _, req := range requirements {
		if ok, _ := utils.Which(req); !ok {
			return true, utils.HighlightError(fmt.Errorf("required CLI dependency %q is not installed or not found in $PATH", req))
		}
	}
	fmt.Fprint(out, "All required CLI dependencies are present.\n\n")

	fmt.Fprint(out, "Checking git repository setup...\n")
	gitCommand := func(args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, "git", args...)
		if out == io.Discard {
			cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		}
		return cmd
	}
	cmd := gitCommand("rev-parse", "--is-inside-work-tree")
	if _, err := cmd.CombinedOutput(); err != nil {
		return false, utils.HighlightError(fmt.Errorf("you're not in a git repository, you'll need to clone one before running plural"))
	}

	cmd = gitCommand("rev-parse", "--abbrev-ref", "HEAD")
	if _, err := cmd.CombinedOutput(); err != nil {
		return true, utils.HighlightError(fmt.Errorf("repository has no initial commit, you can simply commit a blank readme and push to start working"))
	}

	cmd = gitCommand("ls-remote", "--exit-code")
	if _, err := cmd.CombinedOutput(); err != nil {
		return true, utils.HighlightError(fmt.Errorf("repository has no remotes set, make sure that at least one remote is set"))
	}

	url, err := gitCommand("ls-remote", "--get-url").Output()
	if err != nil {
		return true, err
	}

	isHTTPS := strings.HasPrefix(string(url), "http")

	if !dryRun && !ignorePreflights && !isHTTPS {
		fmt.Fprint(out, "\nTesting if git ssh is properly configured...")
		if err := checkGitSSH(gitCommand, out); err != nil {
			if out == io.Discard {
				return true, fmt.Errorf("git SSH access failed. Check your SSH key and agent")
			}
			fmt.Fprintf(out, "%s\n\n", err.Error())
			utils.Warn("Please ensure that you have ssh keys set up for git and that you've added them to your ssh agent. You can use `plural crypto ssh-keygen` to create your first ssh keys then upload the public key to your git provider.\n")
			return true, fmt.Errorf("git ssh is not properly configured")
		}
		fmt.Fprintf(out, " \033[32m (\u2713) \033[0m\n\n") // (✓)
	}

	return true, nil
}

func checkGitSSH(gitCommand func(...string) *exec.Cmd, out io.Writer) error {
	dir, err := os.MkdirTemp("", "scaffolds")
	if err != nil {
		return err
	}
	defer func(path string) {
		err := os.RemoveAll(path)
		if err != nil {
			err := utils.HighlightError(err)
			if err != nil {
				return
			}
		}
	}(dir)

	cmd := gitCommand("clone", "git@github.com:pluralsh/scaffolds.git", dir)
	var b bytes.Buffer
	// Configure the output to display progress as dots
	if out != io.Discard {
		cmd.Stdout = &executor.OutputWriter{Delegate: os.Stdout}
	}
	cmd.Stderr = &b
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("SSH connectivity test failed (cloning git@github.com:pluralsh/scaffolds.git): %s", b.String())
	}

	return nil
}
