package githubapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
)

const apiURL = "https://api.github.com"

type Client struct{ HTTP *http.Client }
type User struct {
	Login string `json:"login"`
}
type Email struct {
	Email   string `json:"email"`
	Primary bool   `json:"primary"`
}
type Repository struct {
	Name   string `json:"name"`
	SSHURL string `json:"ssh_url"`
}

func (c *Client) request(ctx context.Context, method, path string, body, out any) error {
	var reader *bytes.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	} else {
		reader = bytes.NewReader(nil)
	}
	req, err := http.NewRequestWithContext(ctx, method, apiURL+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("github API %s %s: %s", method, path, resp.Status)
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}
func (c *Client) User(ctx context.Context) (User, error) {
	var v User
	return v, c.request(ctx, http.MethodGet, "/user", nil, &v)
}
func (c *Client) Emails(ctx context.Context) ([]Email, error) {
	var v []Email
	return v, c.request(ctx, http.MethodGet, "/user/emails?per_page=10", nil, &v)
}
func (c *Client) Organizations(ctx context.Context) ([]User, error) {
	var v []User
	return v, c.request(ctx, http.MethodGet, "/user/orgs?per_page=10", nil, &v)
}

type Release struct {
	TagName string `json:"tag_name"`
}

func (c *Client) Releases(ctx context.Context, owner, repo string) ([]Release, error) {
	var v []Release
	return v, c.request(ctx, http.MethodGet, "/repos/"+owner+"/"+repo+"/releases?per_page=10", nil, &v)
}

func (c *Client) CreateRepository(ctx context.Context, owner, name string) (Repository, error) {
	path := "/user/repos"
	if owner != "" {
		path = "/orgs/" + url.PathEscape(owner) + "/repos"
	}
	var v Repository
	return v, c.request(ctx, http.MethodPost, path, map[string]any{"name": name, "private": true, "auto_init": true}, &v)
}
func (c *Client) CreateKey(ctx context.Context, owner, repo, key string) error {
	return c.request(ctx, http.MethodPost, "/repos/"+owner+"/"+repo+"/keys", map[string]any{"key": key, "title": "plural key", "read_only": false}, nil)
}
func (c *Client) IsStarred(ctx context.Context, owner, repo string) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL+"/user/starred/"+url.PathEscape(owner)+"/"+url.PathEscape(repo), nil)
	if err != nil {
		return false, err
	}
	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false, fmt.Errorf("github API star check: %s", resp.Status)
	}
	return true, nil
}
func (c *Client) Star(ctx context.Context, owner, repo string) error {
	return c.request(ctx, http.MethodPut, "/user/starred/"+owner+"/"+repo, nil, nil)
}
