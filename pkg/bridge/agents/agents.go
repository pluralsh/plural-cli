// Package agents exposes resumable Console agent runs to presentation layers.
package agents

import (
	"context"
	"errors"
	"strings"

	gqlclient "github.com/pluralsh/console/go/client"

	"github.com/pluralsh/plural-cli/pkg/bridge"
	"github.com/pluralsh/plural-cli/pkg/console"
)

const (
	defaultListLimit = int64(50)
	defaultPageSize  = 10
)

var errNoConsole = errors.New("connect a Console profile before browsing agent runs")

type Summary struct {
	ID         string
	Repository string
	Branch     string
	Provider   string
	Prompt     string
	PRRef      string
}

type Detail struct {
	Summary
	PullRequests []PullRequest
}

type PullRequest struct {
	ID     string
	Ref    string
	Status string
	Title  string
	URL    string
}

type Page struct {
	Items     []Summary
	EndCursor string
	HasNext   bool
}

type Loader interface {
	List(context.Context, *string, string) (Page, error)
	Get(context.Context, string) (Detail, error)
	Resume(ctx context.Context, id, repoPath, prRef string) error
}

type ConsoleResolver interface {
	ActiveConsole(context.Context) (url, token string, err error)
}

type API = console.AgentRunsClient

type ClientFactory func(token, url string) (API, error)

type Service struct {
	resolve   ConsoleResolver
	newClient ClientFactory
	session   Session
	pageSize  int
}

func NewService(resolve ConsoleResolver) *Service {
	return &Service{
		resolve: resolve,
		newClient: func(token, url string) (API, error) {
			return console.NewAgentRunsClient(token, url), nil
		},
		pageSize: defaultPageSize,
	}
}

func (s *Service) client(ctx context.Context) (API, error) {
	if s.resolve == nil {
		return nil, &bridge.Error{Code: bridge.ErrorUnauthenticated, Err: errNoConsole}
	}
	url, token, err := s.resolve.ActiveConsole(ctx)
	if err != nil {
		return nil, err
	}
	return s.newClient(token, url)
}

func (s *Service) List(ctx context.Context, after *string, query string) (Page, error) {
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	client, err := s.client(ctx)
	if err != nil {
		return Page{}, err
	}
	size := s.pageSize
	if size <= 0 {
		size = defaultPageSize
	}
	var page Page
	var cursor *string
	for {
		if err := ctx.Err(); err != nil {
			return Page{}, err
		}
		runs, err := client.ListAgentRunsPage(cursor, defaultListLimit)
		if err != nil {
			return Page{}, err
		}
		for _, edge := range runs.GetEdges() {
			run := edge.GetNode()
			if after != nil {
				if run.GetID() == *after {
					after = nil
				}
				continue
			}
			if !resumable(run) {
				continue
			}
			item := summaryFromRun(run)
			if !matches(item, query) {
				continue
			}
			if len(page.Items) == size {
				page.HasNext = true
				return page, nil
			}
			page.Items = append(page.Items, item)
			page.EndCursor = item.ID
		}
		info := runs.GetPageInfo()
		next := info.GetEndCursor()
		if !info.GetHasNextPage() || next == nil || *next == "" || cursor != nil && *cursor == *next {
			return page, nil
		}
		cursor = next
	}
}

func (s *Service) Get(ctx context.Context, id string) (Detail, error) {
	if err := ctx.Err(); err != nil {
		return Detail{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return Detail{}, &bridge.Error{Code: bridge.ErrorInvalid, Err: errors.New("agent run id is required")}
	}
	client, err := s.client(ctx)
	if err != nil {
		return Detail{}, err
	}
	run, err := client.GetAgentRun(id)
	if err != nil {
		return Detail{}, err
	}
	if !resumable(run) {
		return Detail{}, &bridge.Error{Code: bridge.ErrorUnavailable, Err: errors.New("agent run has no uploaded session")}
	}
	return detailFromRun(run), nil
}

func resumable(run *gqlclient.AgentRunMinimalFragment) bool {
	return run != nil && run.GetUpload() != nil && run.GetUpload().GetSession() != nil
}

func summaryFromRun(run *gqlclient.AgentRunMinimalFragment) Summary {
	summary := Summary{ID: run.GetID(), Repository: run.GetRepository(), Prompt: run.GetPrompt()}
	if run.GetBranch() != nil {
		summary.Branch = *run.GetBranch()
	}
	if run.GetRuntime() != nil && run.GetRuntime().GetType() != nil {
		summary.Provider = string(*run.GetRuntime().GetType())
	}
	for _, pr := range run.GetPullRequests() {
		if pr != nil && pr.GetRef() != nil && strings.TrimSpace(*pr.GetRef()) != "" {
			summary.PRRef = *pr.GetRef()
			break
		}
	}
	return summary
}

func detailFromRun(run *gqlclient.AgentRunMinimalFragment) Detail {
	detail := Detail{Summary: summaryFromRun(run)}
	for _, pr := range run.GetPullRequests() {
		if pr == nil || pr.GetRef() == nil || strings.TrimSpace(*pr.GetRef()) == "" {
			continue
		}
		item := PullRequest{ID: pr.GetID(), Ref: *pr.GetRef(), URL: pr.GetURL()}
		if pr.GetStatus() != nil {
			item.Status = string(*pr.GetStatus())
		}
		if pr.GetTitle() != nil {
			item.Title = *pr.GetTitle()
		}
		detail.PullRequests = append(detail.PullRequests, item)
	}
	return detail
}

func matches(item Summary, query string) bool {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return true
	}
	return strings.Contains(strings.ToLower(strings.Join([]string{item.ID, item.Repository, item.Branch, item.Provider, item.Prompt, item.PRRef}, " ")), query)
}
