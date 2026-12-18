package workbenches

import (
	"context"
	"fmt"
	"testing"
	"time"

	gqlclient "github.com/pluralsh/console/go/client"

	"github.com/pluralsh/plural-cli/pkg/console"
)

type fakeResolver struct{}

func (fakeResolver) ActiveConsole(context.Context) (string, string, error) {
	return "https://console.example.com", "token", nil
}

type fakeAPI struct{}

func (fakeAPI) ListWorkbenches(*string, *int64, *string) (*gqlclient.ListWorkbenches_Workbenches, error) {
	return nil, nil
}
func (fakeAPI) ListWorkbenchJobs(string, int, int) ([]console.WorkbenchJob, error) { return nil, nil }
func (fakeAPI) CreateQueuedPrompt(string, string, time.Time) (*gqlclient.QueuedPromptFragment, error) {
	return &gqlclient.QueuedPromptFragment{ID: "prompt-1"}, nil
}

func TestFollowUpQueuesPromptForSelectedJob(t *testing.T) {
	service := NewService(fakeResolver{})
	service.newClient = func(string, string) (API, error) { return fakeAPI{}, nil }
	result, err := service.FollowUp(t.Context(), "job-1", "verify the fix", 0)
	if err != nil {
		t.Fatal(err)
	}
	if result.ID != "prompt-1" || result.WorkbenchID != "job-1" {
		t.Fatalf("unexpected result: %#v", result)
	}
}

type pagedJobs struct{ fakeAPI }

func (pagedJobs) ListWorkbenches(after *string, _ *int64, _ *string) (*gqlclient.ListWorkbenches_Workbenches, error) {
	result := &gqlclient.ListWorkbenches_Workbenches{}
	id := "jobs"
	if after == nil {
		id = "empty"
		result.PageInfo.HasNextPage = true
		result.PageInfo.EndCursor = &id
	}
	result.Edges = []*gqlclient.ListWorkbenches_Workbenches_Edges{{Node: &gqlclient.WorkbenchFragment{ID: id, Name: id}}}
	return result, nil
}

func (pagedJobs) ListWorkbenchJobs(id string, page, size int) ([]console.WorkbenchJob, error) {
	var jobs []console.WorkbenchJob
	if id == "jobs" {
		for i := (page - 1) * size; i < min(page*size, 23); i++ {
			jobs = append(jobs, console.WorkbenchJob{ID: fmt.Sprintf("job-%02d", i), WorkbenchID: id})
		}
	}
	return jobs, nil
}

func TestJobPagesIncludeLaterWorkbenchesAndOlderJobs(t *testing.T) {
	service := NewService(fakeResolver{})
	service.newClient = func(string, string) (API, error) { return pagedJobs{}, nil }
	var after *string
	for i, size := range []int{10, 10, 3} {
		page, err := service.List(t.Context(), after, "")
		if err != nil || len(page.Items) != size || page.HasNext != (i < 2) {
			t.Fatalf("page %d: %+v, %v", i+1, page, err)
		}
		for j, item := range page.Items {
			if item.ID != fmt.Sprintf("job-%02d", 10*i+j) {
				t.Fatalf("unexpected job on page %d: %s", i+1, item.ID)
			}
		}
		after = &page.EndCursor
	}
	filtered, err := service.List(t.Context(), nil, "job-22")
	if err != nil || len(filtered.Items) != 1 || filtered.Items[0].ID != "job-22" || filtered.HasNext {
		t.Fatalf("filter missed an older job: %+v, %v", filtered, err)
	}
	detail, err := service.Get(t.Context(), "job-22")
	if err != nil || detail.ID != "job-22" {
		t.Fatalf("could not open an older job: %+v, %v", detail, err)
	}
}
