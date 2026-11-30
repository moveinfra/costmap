package upcloud

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testClient(base string) *client {
	return &client{base: base, token: testToken, http: newHTTPClient(nil), retryWait: time.Millisecond}
}

// The HTTP client of the provider refuses every method except GET before anything is sent.
func TestOnlyGETIsSent(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	c := testClient(srv.URL)
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS", "get"} {
		req, err := http.NewRequest(method, srv.URL+"/1.3/server", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := c.http.Do(req)
		if err == nil {
			resp.Body.Close()
			t.Errorf("%s was sent", method)
			continue
		}
		if !errors.Is(err, errNotGET) {
			t.Errorf("%s: error = %v", method, err)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("%d requests reached the server", hits.Load())
	}
	if err := c.get(context.Background(), "/1.3/account", nil, nil); err != nil || hits.Load() != 1 {
		t.Errorf("GET failed: %v (hits %d)", err, hits.Load())
	}
}

// No source file of the package may name another HTTP method or build a request outside the client.
func TestSourceUsesOnlyGET(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	forbidden := regexp.MustCompile(`MethodPost|MethodPut|MethodPatch|MethodDelete|"POST"|"PUT"|"PATCH"|"DELETE"|\.Post\(|\.PostForm\(|http\.Get\(|http\.Head\(`)
	newRequest := regexp.MustCompile(`http\.NewRequest`)
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if m := forbidden.Find(src); m != nil {
			t.Errorf("%s uses %s", name, m)
		}
		if n := len(newRequest.FindAll(src, -1)); n > 0 && name != "client.go" {
			t.Errorf("%s builds HTTP requests outside the client", name)
		} else if name == "client.go" && n != 1 {
			t.Errorf("client.go builds requests in %d places, want 1", n)
		}
	}
}

func TestRedirectIsRefused(t *testing.T) {
	var elsewhere atomic.Int64
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusFound)
	}))
	defer srv.Close()
	err := testClient(srv.URL).get(context.Background(), "/1.3/account", nil, nil)
	if err == nil || elsewhere.Load() != 0 {
		t.Errorf("redirect followed: err %v, hits %d", err, elsewhere.Load())
	}
}

func TestErrorShapes(t *testing.T) {
	cases := []struct {
		fixture string
		status  int
		want    string
	}{
		{"error_not_found.json", 404, "GET /1.3/x: HTTP 404 (NOT_FOUND: The resource you requested does not exist.)"},
		{"error_validation_problem.json", 400, "GET /1.3/x: HTTP 400 (ERROR_INVALID_REQUEST: Query parameter 'limit' is out of range, must be in range from 0 to 100.)"},
	}
	for _, tc := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			w.Write(fixture(t, tc.fixture))
		}))
		err := testClient(srv.URL).get(context.Background(), "/1.3/x", nil, nil)
		srv.Close()
		if err == nil || err.Error() != tc.want || statusOf(err) != tc.status {
			t.Errorf("%s: err = %v", tc.fixture, err)
		}
	}
	// A body that is not JSON (for example an HTML error page) is never copied into the error.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		w.Write([]byte("<html>secret internal detail</html>"))
	}))
	defer srv.Close()
	err := testClient(srv.URL).get(context.Background(), "/1.3/x", nil, nil)
	if err == nil || err.Error() != "GET /1.3/x: HTTP 500" {
		t.Errorf("err = %v", err)
	}
}

func TestErrorsNeverContainTheToken(t *testing.T) {
	// Connection refused, with a query: neither the token nor the full URL is in the error.
	c := testClient("http://127.0.0.1:1")
	err := c.get(context.Background(), "/1.3/price", url.Values{"zone": {"fi-hel1"}}, nil)
	if err == nil || strings.Contains(err.Error(), testToken) || !strings.HasPrefix(err.Error(), "GET /1.3/price: ") {
		t.Errorf("err = %v", err)
	}
	// Bad JSON in a 200 answer.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"account":`)) }))
	defer srv.Close()
	var a accountAnswer
	err = testClient(srv.URL).get(context.Background(), "/1.3/account", nil, &a)
	if err == nil || strings.Contains(err.Error(), testToken) || !strings.Contains(err.Error(), "unexpected answer") {
		t.Errorf("err = %v", err)
	}
}

func TestRetry(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Write([]byte(`{"account":{"username":"u"}}`))
	}))
	defer srv.Close()
	var a accountAnswer
	if err := testClient(srv.URL).get(context.Background(), "/1.3/account", nil, &a); err != nil || a.Account.Username != "u" || calls.Load() != 3 {
		t.Errorf("err %v, calls %d", err, calls.Load())
	}

	// A permanent 503 gives up after three attempts; a 500 is not retried.
	for status, want := range map[int]int64{503: 3, 500: 1, 404: 1} {
		calls.Store(0)
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(status)
		}))
		err := testClient(s.URL).get(context.Background(), "/1.3/account", nil, nil)
		s.Close()
		if statusOf(err) != status || calls.Load() != want {
			t.Errorf("status %d: err %v, calls %d, want %d", status, err, calls.Load(), want)
		}
	}
}

func TestPaged(t *testing.T) {
	mk := func(from, n int) []int {
		out := make([]int, n)
		for i := range out {
			out[i] = from + i
		}
		return out
	}
	key := func(i int) string { return string(rune('a')) + "-" + strings.Repeat("x", 0) + itoa(i) }

	// Three pages: 100, 100, 5.
	var offsets []string
	got, err := paged(func(q url.Values) ([]int, error) {
		offsets = append(offsets, q.Get("limit")+"/"+q.Get("offset"))
		switch q.Get("offset") {
		case "0":
			return mk(0, 100), nil
		case "100":
			return mk(100, 100), nil
		}
		return mk(200, 5), nil
	}, key)
	if err != nil || len(got) != 205 || strings.Join(offsets, " ") != "100/0 100/100 100/200" {
		t.Errorf("len %d, err %v, offsets %v", len(got), err, offsets)
	}

	// An endpoint that ignores offset returns the same full page again: no duplicates, no endless loop.
	calls := 0
	got, err = paged(func(url.Values) ([]int, error) { calls++; return mk(0, 100), nil }, key)
	if err != nil || len(got) != 100 || calls != 2 {
		t.Errorf("ignored offset: len %d, err %v, calls %d", len(got), err, calls)
	}

	// Exactly one full page: the second, empty page ends the loop.
	calls = 0
	got, err = paged(func(q url.Values) ([]int, error) {
		calls++
		if q.Get("offset") == "0" {
			return mk(0, 100), nil
		}
		return nil, nil
	}, key)
	if err != nil || len(got) != 100 || calls != 2 {
		t.Errorf("one full page: len %d, err %v, calls %d", len(got), err, calls)
	}

	// An error on a later page keeps the earlier items.
	boom := errors.New("boom")
	got, err = paged(func(q url.Values) ([]int, error) {
		if q.Get("offset") == "0" {
			return mk(0, 100), nil
		}
		return nil, boom
	}, key)
	if !errors.Is(err, boom) || len(got) != 100 {
		t.Errorf("partial: len %d, err %v", len(got), err)
	}
}

func itoa(i int) string {
	b, _ := json.Marshal(i)
	return string(b)
}

func TestClip(t *testing.T) {
	if got := clip("line1\nline2\x00", 100); got != "line1 line2 " {
		t.Errorf("clip control chars: %q", got)
	}
	if got := clip("ääää", 3); got != "ä..." {
		t.Errorf("clip utf-8: %q", got)
	}
}

func TestTolerantTypes(t *testing.T) {
	var v struct {
		A yesNo  `json:"a"`
		B yesNo  `json:"b"`
		C yesNo  `json:"c"`
		D yesNo  `json:"d"`
		N number `json:"n"`
		S number `json:"s"`
		X number `json:"x"`
		Z number `json:"z"`
		I number `json:"i"`
		T text   `json:"t"`
		U text   `json:"u"`
		E stamp  `json:"e"`
		R stamp  `json:"r"`
		Q stamp  `json:"q"`
		L labels `json:"l"`
		M labels `json:"m"`
	}
	in := `{"a":"yes","b":"no","c":true,"n":1.5,"s":"1024","x":null,"z":"abc","i":"Infinity","t":"0","u":0,
		"e":1792432212,"r":"2026-10-19T17:50:15Z","q":"garbage",
		"l":{"label":[{"key":"env","value":"prod"}]},"m":[{"key":"team","value":"a"}]}`
	if err := json.Unmarshal([]byte(in), &v); err != nil {
		t.Fatal(err)
	}
	if !v.A || v.B || !v.C || v.D {
		t.Errorf("yesNo: %v %v %v %v", v.A, v.B, v.C, v.D)
	}
	if v.N != n(1.5) || v.S != n(1024) || v.X.Set || v.Z.Set || v.I.Set {
		t.Errorf("number: %+v %+v %+v %+v %+v", v.N, v.S, v.X, v.Z, v.I)
	}
	if v.T != "0" || v.U != "0" {
		t.Errorf("text: %q %q", v.T, v.U)
	}
	if v.E.T == nil || v.E.T.Format(time.RFC3339) != "2026-10-19T17:50:12Z" || v.R.T == nil || v.R.T.Format(time.RFC3339) != "2026-10-19T17:50:15Z" || v.Q.T != nil {
		t.Errorf("stamp: %v %v %v", v.E.T, v.R.T, v.Q.T)
	}
	if len(v.L) != 1 || v.L[0].Key != "env" || len(v.M) != 1 || v.M[0].Value != "a" {
		t.Errorf("labels: %v %v", v.L, v.M)
	}
}

// The server struct has no field for the VNC password, so decoding drops it.
func TestServerDetailDropsPassword(t *testing.T) {
	var a struct {
		Server server `json:"server"`
	}
	if err := json.Unmarshal(fixture(t, "server_detail.json"), &a); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(a)
	if strings.Contains(string(out), "EXAMPLE0") || strings.Contains(strings.ToLower(string(out)), "password") {
		t.Errorf("the decoded server still holds the password: %s", out)
	}
	if len(a.Server.StorageDevices.Device) != 1 || !a.Server.StorageDevices.Device[0].PartOfPlan || a.Server.Firewall != "on" {
		t.Errorf("server detail: %+v", a.Server)
	}
}
