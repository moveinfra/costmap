package server

import (
	"context"
	"net/http"
	"testing"
)

// Get answers in process what a signed-in page gets over HTTP, byte for byte; it can only read, and it refuses the
// event stream (which does not end) and anything that is not a path.
func TestGetAnswersAsThePageIsAnswered(t *testing.T) {
	e := newEnv(t).login()
	id := e.addAccount(map[string]string{"provider": "aws", "name": "prod", "aws_profile": "sandbox"})
	scan := testScan(id, "prod", "aws")
	scan.AccountID = id
	if err := e.store.SaveScan(scan); err != nil {
		t.Fatal(err)
	}
	res := scan.Resources[0].ID
	for _, path := range []string{"/api/state", "/api/view?currency=EUR", "/api/view?currency=native", "/api/findings?currency=USD", "/api/gaps", "/api/policy",
		"/api/history?account=" + id + "&currency=EUR", "/api/resource?id=" + res + "&currency=EUR", "/api/history?id=" + res + "&currency=native", "/api/export?format=csv", "/"} {
		over := e.do("GET", path, nil)
		status, body, err := e.srv.Get(context.Background(), path)
		if err != nil || status != over.status || string(body) != over.body {
			t.Errorf("GET %s: in process %d %v %q, over HTTP %d %q", path, status, err, body, over.status, over.body)
		}
	}
	// An error answer is returned as it is, not as an error of Get.
	if status, body, err := e.srv.Get(context.Background(), "/api/resource?id=nope&currency=EUR"); err != nil || status != http.StatusNotFound || len(body) == 0 {
		t.Errorf("unknown resource: %d %v %s", status, err, body)
	}
	if status, _, err := e.srv.Get(context.Background(), "/api/nothing"); err != nil || status != http.StatusNotFound {
		t.Errorf("unknown route: %d %v", status, err)
	}
	// A route that only takes a write is not reached by a GET.
	before := len(e.state().Accounts)
	if status, _, _ := e.srv.Get(context.Background(), "/api/data/delete"); status == http.StatusOK {
		t.Error("GET reached a write")
	}
	if len(e.state().Accounts) != before || len(e.store.LatestScans()) != 1 {
		t.Error("Get changed something")
	}
	for _, bad := range []string{"/api/events", "/api/events?x=1", "api/state", "//elsewhere/api/state", "http://127.0.0.1/api/state", ""} {
		if _, _, err := e.srv.Get(context.Background(), bad); err == nil {
			t.Errorf("Get(%q) was accepted", bad)
		}
	}
	if _, _, err := New(Deps{}).Get(context.Background(), "/api/state"); err == nil {
		t.Error("Get without a store was accepted")
	}
}
