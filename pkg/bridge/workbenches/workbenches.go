// Package workbenches exposes recent Console workbench jobs and queued prompts.
package workbenches

import (
	"context"
	"errors"
	"strings"
	"time"

	gqlclient "github.com/pluralsh/console/go/client"

	"github.com/pluralsh/plural-cli/pkg/bridge"
	"github.com/pluralsh/plural-cli/pkg/console"
)

const defaultPageSize = 10

var errNoConsole = errors.New("connect a Console profile before browsing workbench jobs")

type Summary struct {
	ID            string
	WorkbenchID   string
	WorkbenchName string
	Prompt        string
	Status        string
	InsertedAt    string
}

type Detail struct {
	Summary
	UpdatedAt string
}

type Page struct {
	Items     []Summary
	EndCursor string
	HasNext   bool
}

type PromptResult struct {
	ID          string
	Prompt      string
	DequeueAt   string
	WorkbenchID string
}

type Loader interface {
	List(context.Context, *string, string) (Page, error)
	Get(context.Context, string) (Detail, error)
	FollowUp(context.Context, string, string, time.Duration) (PromptResult, error)
}

type ConsoleResolver interface {
	ActiveConsole(context.Context) (url, token string, err error)
}

type API interface {
	ListWorkbenches(after *string, first *int64, query *string) (*gqlclient.ListWorkbenches_Workbenches, error)
	ListWorkbenchJobs(workbenchID string, page, perPage int) ([]console.WorkbenchJob, error)
	CreateQueuedPrompt(jobID, prompt string, dequeueAt time.Time) (*gqlclient.QueuedPromptFragment, error)
}

type ClientFactory func(token, url string) (API, error)

type Service struct {
	resolve   ConsoleResolver
	newClient ClientFactory
}

func NewService(resolve ConsoleResolver) *Service {
	return &Service{
		resolve: resolve,
		newClient: func(token, url string) (API, error) {
			return console.NewConsoleClient(token, url)
		},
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

	var page Page
	err = walkJobs(ctx, client, func(item Summary) bool {
		if after != nil {
			if item.ID == *after {
				after = nil
			}
			return true
		}
		if !matches(item, query) {
			return true
		}
		if len(page.Items) == defaultPageSize {
			page.HasNext = true
			return false
		}
		page.Items = append(page.Items, item)
		page.EndCursor = item.ID
		return true
	})
	return page, err
}

// Walk the newest batch from each workbench before visiting older jobs.
// Stop as soon as the caller has enough matching rows or finds its detail.
func walkJobs(ctx context.Context, client API, visit func(Summary) bool) error {
	var after *string
	var more []*gqlclient.WorkbenchFragment
	first := int64(20)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		workbenches, err := client.ListWorkbenches(after, &first, nil)
		if err != nil {
			return err
		}
		for _, edge := range workbenches.GetEdges() {
			if workbench := edge.GetNode(); workbench != nil {
				more = append(more, workbench)
			}
		}
		info := workbenches.GetPageInfo()
		next := info.GetEndCursor()
		if !info.GetHasNextPage() || next == nil || *next == "" || after != nil && *after == *next {
			break
		}
		after = next
	}
	last := make(map[string]string)
	for number := 1; len(more) > 0; number++ {
		current := more
		more = nil
		for _, workbench := range current {
			if err := ctx.Err(); err != nil {
				return err
			}
			id := workbench.GetID()
			jobs, err := client.ListWorkbenchJobs(id, number, defaultPageSize)
			if err != nil {
				return err
			}
			if len(jobs) == 0 || last[id] == jobs[len(jobs)-1].ID {
				continue
			}
			last[id] = jobs[len(jobs)-1].ID
			for _, job := range jobs {
				if !visit(summaryFromJob(job, workbench.GetName())) {
					return nil
				}
			}
			if len(jobs) == defaultPageSize {
				more = append(more, workbench)
			}
		}
	}
	return nil
}

func (s *Service) Get(ctx context.Context, id string) (Detail, error) {
	if err := ctx.Err(); err != nil {
		return Detail{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return Detail{}, &bridge.Error{Code: bridge.ErrorInvalid, Err: errors.New("workbench job id is required")}
	}
	client, err := s.client(ctx)
	if err != nil {
		return Detail{}, err
	}
	var detail Detail
	err = walkJobs(ctx, client, func(item Summary) bool {
		if item.ID != id {
			return true
		}
		detail = Detail{Summary: item}
		return false
	})
	if err != nil || detail.ID != "" {
		return detail, err
	}
	return Detail{}, &bridge.Error{Code: bridge.ErrorUnavailable, Err: errors.New("workbench job was not found")}
}

func (s *Service) FollowUp(ctx context.Context, jobID, prompt string, deferBy time.Duration) (PromptResult, error) {
	if err := ctx.Err(); err != nil {
		return PromptResult{}, err
	}
	jobID = strings.TrimSpace(jobID)
	prompt = strings.TrimSpace(prompt)
	if jobID == "" {
		return PromptResult{}, &bridge.Error{Code: bridge.ErrorInvalid, Err: errors.New("workbench job id is required")}
	}
	if prompt == "" {
		return PromptResult{}, &bridge.Error{Code: bridge.ErrorInvalid, Err: errors.New("prompt cannot be empty")}
	}
	client, err := s.client(ctx)
	if err != nil {
		return PromptResult{}, err
	}
	dequeueAt := time.Now().Add(deferBy)
	queued, err := client.CreateQueuedPrompt(jobID, prompt, dequeueAt)
	if err != nil {
		return PromptResult{}, err
	}
	return PromptResult{ID: queued.GetID(), Prompt: prompt, DequeueAt: dequeueAt.Format(time.RFC3339Nano), WorkbenchID: jobID}, nil
}

func summaryFromJob(job console.WorkbenchJob, workbenchName string) Summary {
	return Summary{
		ID:            job.ID,
		WorkbenchID:   job.WorkbenchID,
		WorkbenchName: workbenchName,
		Prompt:        job.Prompt,
		Status:        job.Status,
		InsertedAt:    job.InsertedAt,
	}
}

func matches(item Summary, query string) bool {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return true
	}
	return strings.Contains(strings.ToLower(strings.Join([]string{item.ID, item.WorkbenchID, item.WorkbenchName, item.Prompt, item.Status}, " ")), query)
}
