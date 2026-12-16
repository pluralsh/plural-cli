//go:build !linux

package scm

import "github.com/cli/browser"

func openGitHubURL(link string) error {
	return browser.OpenURL(link)
}
