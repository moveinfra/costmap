package gcp

import (
	"context"
	"testing"
)

// The project picker lists every page of the active projects, sorted by id, with GET requests only.
func TestProjects(t *testing.T) {
	f := newFakeGoogle(t)
	f.routes["/crm/v3/projects:search"] = "crm_search_1.json"
	f.routes["/crm/v3/projects:search p2"] = "crm_search_2.json"
	p, calls := testProvider(t, f, true)
	got, err := p.Projects(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []ProjectInfo{{"analytics-654321", ""}, {"example-project-123456", "Example Shop"}, {"shop-prod-123456", "Shop production"}}
	if len(got) != len(want) {
		t.Fatalf("projects %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("project %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	if len(*calls) != 2 {
		t.Errorf("%d requests, want 2", len(*calls))
	}
	for _, r := range f.reqs {
		if r.Method != "GET" || r.URL.Query().Get("query") != "state:ACTIVE" {
			t.Errorf("request %s %s", r.Method, r.URL)
		}
	}
}
