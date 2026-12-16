package agents

import (
	"context"
	"fmt"
	"testing"

	gqlclient "github.com/pluralsh/console/go/client"
)

type fakeResolver struct{}

func (fakeResolver) ActiveConsole(context.Context) (string, string, error) {
	return "https://console.example.com", "token", nil
}

type fakeAPI struct {
	runs []*gqlclient.AgentRunMinimalFragment
}

func (f fakeAPI) ListAgentRunsPage(after *string, first int64) (*gqlclient.ListAgentRunsMinimal_AgentRuns, error) {
	page := &gqlclient.ListAgentRunsMinimal_AgentRuns{}
	for _, run := range f.runs {
		if after != nil {
			if *after == run.ID {
				after = nil
			}
			continue
		}
		if int64(len(page.Edges)) == first {
			page.PageInfo.HasNextPage = true
			break
		}
		page.Edges = append(page.Edges, &gqlclient.ListAgentRunsMinimal_AgentRuns_Edges{Node: run})
		page.PageInfo.EndCursor = &run.ID
	}
	return page, nil
}
func (f fakeAPI) GetAgentRun(id string) (*gqlclient.AgentRunMinimalFragment, error) {
	for _, run := range f.runs {
		if run.ID == id {
			return run, nil
		}
	}
	return nil, nil
}

func TestListOnlyReturnsResumableRuns(t *testing.T) {
	session := "https://example.com/session.tgz"
	provider := gqlclient.AgentRuntimeTypeCodex
	branch := "main"
	service := NewService(fakeResolver{})
	service.newClient = func(string, string) (API, error) {
		return fakeAPI{runs: []*gqlclient.AgentRunMinimalFragment{
			{ID: "ready", Repository: "git@github.com:acme/repo.git", Branch: &branch, Prompt: "fix it", Runtime: &gqlclient.AgentRunMinimalFragment_Runtime{Type: provider}, Upload: &gqlclient.AgentRunMinimalFragment_Upload{Session: &session}},
			{ID: "missing", Repository: "repo"},
		}}, nil
	}
	page, err := service.List(t.Context(), nil, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].ID != "ready" {
		t.Fatalf("unexpected page: %#v", page)
	}
}

func TestResumablePagesCrossConsoleBatchBoundary(t *testing.T) {
	api := fakeAPI{}
	for i := 0; i < 63; i++ {
		run := resumableRun(fmt.Sprintf("run-%02d", i), "")
		if i%2 == 0 {
			run.Upload = nil
		} else {
			run.Prompt = "match"
		}
		api.runs = append(api.runs, run)
	}
	service := NewService(fakeResolver{})
	service.newClient = func(string, string) (API, error) { return api, nil }
	var after *string
	for i := 0; i < 4; i++ {
		page, err := service.List(t.Context(), after, "match")
		if err != nil || len(page.Items) != min(10, 31-i*10) || page.HasNext != (i < 3) {
			t.Fatalf("page %d: %+v, %v", i+1, page, err)
		}
		for j, item := range page.Items {
			if item.ID != fmt.Sprintf("run-%02d", 2*(10*i+j)+1) {
				t.Fatalf("unexpected run on page %d: %s", i+1, item.ID)
			}
		}
		after = &page.EndCursor
	}
}
