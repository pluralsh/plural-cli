package scm

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type githubOAuthClient struct {
	polled bool
}

func (c *githubOAuthClient) PostForm(endpoint string, form url.Values) (*http.Response, error) {
	var body string
	switch endpoint {
	case "https://github.com/login/device/code":
		body = `{"verification_uri":"https://github.com/login/device","user_code":"TEST-CODE","device_code":"private-code","interval":0,"expires_in":60}`
	case "https://github.com/login/oauth/access_token":
		if form.Get("device_code") != "private-code" {
			return nil, errors.New("missing device code")
		}
		c.polled = true
		body = `{"access_token":"private-token","token_type":"bearer"}`
	default:
		return nil, errors.New("unexpected OAuth endpoint")
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}, nil
}

func TestGitHubDeviceLoginKeepsPollingWithManualLink(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
	}{
		{"launcher reported success", nil},
		{"launcher failed", errors.New("snap-confine: cap_dac_override")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const link = "https://github.com/login/device"
			var out bytes.Buffer
			client := &githubOAuthClient{}
			opened := false
			flow := githubLoginFlow(&out, func(target string) error {
				opened = true
				if target != link || !strings.Contains(out.String(), link) {
					t.Fatal("expected a manual link before launching GitHub")
				}
				return tt.err
			})
			flow.Stdin = strings.NewReader("\n")
			flow.HTTPClient = client
			token, err := flow.DetectFlow()
			if err != nil || !opened || !client.polled || token == nil || token.Token != "private-token" {
				t.Fatalf("device flow did not finish, opened=%v polled=%v err=%v", opened, client.polled, err)
			}
			got := out.String()
			if !strings.Contains(got, "TEST-CODE") || !strings.Contains(got, "Waiting for GitHub approval") ||
				strings.Contains(got, "private-") || strings.Contains(got, "cap_dac_override") {
				t.Fatal("unexpected device login output")
			}
		})
	}
}

func TestGitHubWebLoginPreservesBrowserFailure(t *testing.T) {
	var out bytes.Buffer
	want := errors.New("no browser")
	flow := githubLoginFlow(&out, func(string) error { return want })
	err := flow.BrowseURL("https://github.com/login/oauth/authorize?state=private")
	if !errors.Is(err, want) || out.Len() != 0 {
		t.Fatal("web login must return the launcher error without printing the OAuth URL")
	}
}

func TestGitHubDeviceUsesSystemBrowser(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux browser launch")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "xdg-open")
	target := filepath.Join(dir, "opened")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	t.Setenv("PATH", dir)
	t.Setenv("BROWSER", filepath.Join(dir, "other-browser"))
	t.Setenv("TEST_TARGET", target)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf '%s' \"$1\" > \"$TEST_TARGET\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := openGitHubURL(githubDeviceURL); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != githubDeviceURL {
		t.Fatalf("system launcher received %q, err=%v", got, err)
	}
}
