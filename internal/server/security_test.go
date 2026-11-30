package server

import (
	"fmt"
	"net"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/moveinfra/costmap/internal/store"
)

func TestListenRefusesEverythingButLoopback(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, addr := range []string{
		"0.0.0.0:0", ":0", "localhost:0", "[::1]:0", "[::]:0", "192.0.2.10:0", "127.0.0.2:0", "127.1:0",
		"127.0.0.1", "127.0.0.1:http", "127.0.0.1:99999", "127.0.0.1:-1", "127.0.0.1:08585", "", "example.com:80",
	} {
		s := New(Deps{Store: st})
		if link, err := s.Listen(addr); err == nil {
			_ = s.ln.Close()
			t.Errorf("Listen(%q) accepted: %s", addr, link)
		}
	}
	if _, err := New(Deps{}).Listen("127.0.0.1:0"); err == nil {
		t.Error("Listen without a store accepted")
	}
	if err := New(Deps{Store: st}).Serve(t.Context()); err == nil {
		t.Error("Serve before Listen accepted")
	}

	s := New(Deps{Store: st})
	link, err := s.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer s.ln.Close()
	tcp := s.ln.Addr().(*net.TCPAddr)
	if s.ln.Addr().Network() != "tcp" || tcp.IP.To4() == nil || !tcp.IP.Equal(net.IPv4(127, 0, 0, 1)) {
		t.Fatalf("bound to %v", s.ln.Addr())
	}
	want := fmt.Sprintf("http://127.0.0.1:%d/auth?code=", tcp.Port)
	if !strings.HasPrefix(link, want) || len(link)-len(want) < 26 {
		t.Fatalf("link = %q", link)
	}
	if strings.Contains(link, s.session) {
		t.Fatal("the link carries the session secret")
	}
	if _, err := s.Listen("127.0.0.1:0"); err == nil {
		t.Fatal("second Listen accepted")
	}
}

func assertSecurityHeaders(t *testing.T, what string, a answer) {
	t.Helper()
	want := map[string]string{
		"Content-Security-Policy": "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'",
		"X-Content-Type-Options":  "nosniff",
		"X-Frame-Options":         "DENY",
		"Referrer-Policy":         "no-referrer",
		"Cache-Control":           "no-store",
	}
	for k, v := range want {
		if got := a.header.Get(k); got != v {
			t.Errorf("%s: header %s = %q, want %q", what, k, got, v)
		}
	}
	for k := range a.header {
		if strings.HasPrefix(strings.ToLower(k), "access-control-") {
			t.Errorf("%s: CORS header %s present", what, k)
		}
	}
}

func TestSecurityMatrix(t *testing.T) {
	e := newEnv(t).login()
	port := e.srv.port
	good := fmt.Sprintf("127.0.0.1:%d", port)
	origin := "http://" + good

	cases := []struct {
		name   string
		method string
		path   string
		body   any
		opts   []reqOpt
		status int
		code   string // expected JSON error code; "" = do not check
	}{
		// Host allow-list (DNS rebinding).
		{"host: rebinding name", "GET", "/api/state", nil, []reqOpt{host(fmt.Sprintf("evil.example:%d", port))}, 403, "forbidden"},
		{"host: no port", "GET", "/api/state", nil, []reqOpt{host("127.0.0.1")}, 403, "forbidden"},
		{"host: other port", "GET", "/api/state", nil, []reqOpt{host(fmt.Sprintf("127.0.0.1:%d", port+1))}, 403, "forbidden"},
		{"host: other loopback", "GET", "/api/state", nil, []reqOpt{host(fmt.Sprintf("127.0.0.2:%d", port))}, 403, "forbidden"},
		{"host: ipv6 loopback", "GET", "/api/state", nil, []reqOpt{host(fmt.Sprintf("[::1]:%d", port))}, 403, "forbidden"},
		{"host: suffix trick", "GET", "/api/state", nil, []reqOpt{host(fmt.Sprintf("127.0.0.1:%d.evil.example", port))}, 403, "forbidden"},
		{"host: prefix trick", "GET", "/api/state", nil, []reqOpt{host(fmt.Sprintf("evil.127.0.0.1:%d", port))}, 403, "forbidden"},
		{"host: page, rebinding name", "GET", "/", nil, []reqOpt{host("evil.example")}, 403, ""},
		{"host: auth, rebinding name", "GET", "/auth?code=x", nil, []reqOpt{host("evil.example")}, 403, ""},
		{"host: 127.0.0.1 ok", "GET", "/api/state", nil, []reqOpt{host(good)}, 200, ""},
		{"host: localhost ok", "GET", "/api/state", nil, []reqOpt{host(fmt.Sprintf("localhost:%d", port))}, 200, ""},

		// Session cookie.
		{"cookie: missing, api", "GET", "/api/state", nil, []reqOpt{noCookie()}, 401, "unauthorized"},
		{"cookie: missing, api write", "POST", "/api/scan", `{}`, []reqOpt{noCookie()}, 401, "unauthorized"},
		{"cookie: missing, events", "GET", "/api/events", nil, []reqOpt{noCookie()}, 401, "unauthorized"},
		{"cookie: missing, unknown api", "GET", "/api/nope", nil, []reqOpt{noCookie()}, 401, "unauthorized"},
		{"cookie: missing, page", "GET", "/", nil, []reqOpt{noCookie()}, 401, ""},
		{"cookie: missing, script", "GET", "/app.js", nil, []reqOpt{noCookie()}, 401, ""},
		{"cookie: missing, unknown path", "GET", "/nope", nil, []reqOpt{noCookie()}, 401, ""},
		{"cookie: wrong value", "GET", "/api/state", nil, []reqOpt{noCookie(), header("Cookie", fmt.Sprintf("costmap_%d=AAAAAAAAAAAAAAAAAAAAAAAAAA", port))}, 401, "unauthorized"},
		{"cookie: empty value", "GET", "/api/state", nil, []reqOpt{noCookie(), header("Cookie", fmt.Sprintf("costmap_%d=", port))}, 401, "unauthorized"},
		{"cookie: other port's name", "GET", "/api/state", nil, []reqOpt{noCookie(), header("Cookie", fmt.Sprintf("costmap_%d=%s", port+1, e.cookie.Value))}, 401, "unauthorized"},
		{"cookie: bearer header is not a session", "GET", "/api/state", nil, []reqOpt{noCookie(), header("Authorization", "Bearer "+e.cookie.Value)}, 401, "unauthorized"},

		// Cross-site and cross-origin requests, with a valid cookie.
		{"csrf: cross-site POST", "POST", "/api/scan", `{}`, []reqOpt{header("Sec-Fetch-Site", "cross-site"), header("Origin", "https://evil.example")}, 403, "forbidden"},
		{"csrf: same-site POST (other local port)", "POST", "/api/scan", `{}`, []reqOpt{header("Sec-Fetch-Site", "same-site"), header("Origin", "http://127.0.0.1:9")}, 403, "forbidden"},
		{"csrf: foreign Origin, no fetch metadata", "POST", "/api/scan", `{}`, []reqOpt{header("Origin", "https://evil.example")}, 403, "forbidden"},
		{"csrf: other port Origin, no fetch metadata", "POST", "/api/scan", `{}`, []reqOpt{header("Origin", "http://127.0.0.1:9")}, 403, "forbidden"},
		{"csrf: cross-site DELETE", "DELETE", "/api/license", nil, []reqOpt{header("Sec-Fetch-Site", "cross-site")}, 403, "forbidden"},
		{"csrf: cross-site PUT", "PUT", "/api/settings", `{"metrics":"off"}`, []reqOpt{header("Sec-Fetch-Site", "cross-site")}, 403, "forbidden"},
		{"csrf: cross-site GET of data", "GET", "/api/view", nil, []reqOpt{header("Sec-Fetch-Site", "cross-site")}, 403, "forbidden"},
		{"csrf: same-site GET of data (script tag on another port)", "GET", "/api/view", nil, []reqOpt{header("Sec-Fetch-Site", "same-site")}, 403, "forbidden"},
		{"csrf: cross-site GET of the page", "GET", "/", nil, []reqOpt{header("Sec-Fetch-Site", "cross-site")}, 403, ""},
		{"csrf: unknown fetch site value", "GET", "/api/state", nil, []reqOpt{header("Sec-Fetch-Site", "bogus")}, 403, "forbidden"},
		{"csrf: same-origin GET ok", "GET", "/api/state", nil, []reqOpt{header("Sec-Fetch-Site", "same-origin")}, 200, ""},
		{"csrf: typed address ok", "GET", "/", nil, []reqOpt{header("Sec-Fetch-Site", "none")}, 200, ""},
		{"csrf: same-origin PUT ok", "PUT", "/api/settings", `{"metrics":"all"}`, []reqOpt{header("Sec-Fetch-Site", "same-origin"), header("Origin", origin)}, 200, ""},

		// Content type of writes.
		{"type: text/plain", "POST", "/api/scan/cancel", `{}`, []reqOpt{header("Content-Type", "text/plain")}, 415, "bad_request"},
		{"type: form", "POST", "/api/scan/cancel", `a=b`, []reqOpt{header("Content-Type", "application/x-www-form-urlencoded")}, 415, "bad_request"},
		{"type: multipart", "POST", "/api/scan/cancel", `x`, []reqOpt{header("Content-Type", "multipart/form-data; boundary=x")}, 415, "bad_request"},
		{"type: missing", "POST", "/api/scan/cancel", `{}`, []reqOpt{func(r *http.Request) { r.Header.Del("Content-Type") }}, 415, "bad_request"},
		{"type: json lookalike", "POST", "/api/scan/cancel", `{}`, []reqOpt{header("Content-Type", "application/jsonp")}, 415, "bad_request"},
		{"type: missing on DELETE", "DELETE", "/api/license", nil, []reqOpt{func(r *http.Request) { r.Header.Del("Content-Type") }}, 415, "bad_request"},
		{"type: missing on PUT", "PUT", "/api/settings", `{"metrics":"all"}`, []reqOpt{func(r *http.Request) { r.Header.Del("Content-Type") }}, 415, "bad_request"},
		{"type: json with charset ok", "POST", "/api/scan/cancel", `{}`, []reqOpt{header("Content-Type", "application/json; charset=utf-8")}, 200, ""},

		// Body size and shape.
		{"body: oversized", "POST", "/api/accounts", `{"provider":"aws","name":"` + strings.Repeat("a", MaxBody) + `"}`, nil, 413, "bad_request"},
		{"body: exactly over the cap on PUT", "PUT", "/api/settings", `{"metrics":"all","x":"` + strings.Repeat("a", MaxBody) + `"}`, nil, 413, "bad_request"},
		{"body: not JSON", "POST", "/api/accounts", `{"provider":`, nil, 400, "bad_request"},
		{"body: wrong JSON shape", "POST", "/api/accounts", `[1,2]`, nil, 400, "bad_request"},

		// Methods and unknown routes.
		{"method: OPTIONS preflight", "OPTIONS", "/api/scan", nil, []reqOpt{header("Origin", "https://evil.example"), header("Access-Control-Request-Method", "POST")}, 405, ""},
		{"method: PATCH", "PATCH", "/api/settings", `{}`, nil, 405, "bad_request"},
		{"method: TRACE", "TRACE", "/api/state", nil, nil, 405, ""},
		{"route: unknown api", "GET", "/api/nope", nil, nil, 404, "not_found"},
		{"route: wrong method on api", "POST", "/api/state", `{}`, nil, 404, "not_found"},
		{"route: GET on a write route", "GET", "/api/scan", nil, nil, 404, "not_found"},
		{"route: unknown page", "GET", "/nope", nil, nil, 404, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := e.do(c.method, c.path, c.body, c.opts...)
			if a.status != c.status {
				t.Fatalf("status = %d, want %d (%s)", a.status, c.status, a.body)
			}
			assertSecurityHeaders(t, c.name, a)
			if c.code != "" {
				if got := a.errCode(t); got != c.code {
					t.Fatalf("error code = %q, want %q", got, c.code)
				}
				if ct := a.header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
					t.Fatalf("content type = %q", ct)
				}
			}
			if strings.Contains(a.body, e.cookie.Value) {
				t.Fatal("a response contains the session secret")
			}
		})
	}
	// None of the refused writes may have had an effect.
	if st := e.state(); len(st.Accounts) != 0 || st.Settings.Metrics != "all" {
		t.Fatalf("a refused request changed state: %+v", st)
	}
}

// The guard checks in a fixed order: Host, cross-origin, Sec-Fetch-Site, method, content type, cookie.
func TestGuardOrder(t *testing.T) {
	e := newEnv(t)
	bad := []reqOpt{host("evil.example"), header("Sec-Fetch-Site", "cross-site"), header("Content-Type", "text/plain")}
	if a := e.do("POST", "/api/scan", `{}`, bad...); a.status != 403 {
		t.Fatalf("wrong host first: %d", a.status)
	}
	if a := e.do("POST", "/api/scan", `{}`, bad[1:]...); a.status != 403 {
		t.Fatalf("cross-site before content type and cookie: %d", a.status)
	}
	if a := e.do("POST", "/api/scan", `{}`, bad[2:]...); a.status != 415 {
		t.Fatalf("content type before cookie: %d", a.status)
	}
	if a := e.do("POST", "/api/scan", `{}`); a.status != 401 {
		t.Fatalf("cookie last: %d", a.status)
	}
}

func TestAuthCodeIsSingleUse(t *testing.T) {
	e := newEnv(t)
	path := strings.TrimPrefix(e.link, e.base)
	code := path[strings.Index(path, "=")+1:]

	// Wrong, empty and missing codes are refused and do not use up the real one.
	for _, p := range []string{"/auth", "/auth?code=", "/auth?code=wrong", "/auth?code=" + code + "x", "/auth?code=" + code[:len(code)-1]} {
		a := e.do("GET", p, nil)
		if a.status != 403 || len(a.header.Values("Set-Cookie")) != 0 {
			t.Fatalf("%s: status %d, cookies %v", p, a.status, a.header.Values("Set-Cookie"))
		}
		assertSecurityHeaders(t, p, a)
	}
	// Neither does a HEAD probe or a write.
	if a := e.do("HEAD", path, nil); a.status != 405 || len(a.header.Values("Set-Cookie")) != 0 {
		t.Fatalf("HEAD: %d", a.status)
	}
	if a := e.do("POST", path, `{}`); a.status != 405 || len(a.header.Values("Set-Cookie")) != 0 {
		t.Fatalf("POST: %d", a.status)
	}
	// Nor a request for another host name.
	if a := e.do("GET", path, nil, host("evil.example")); a.status != 403 {
		t.Fatalf("wrong host: %d", a.status)
	}

	// The launch link may be clicked from anywhere (Sec-Fetch-Site cross-site is fine for /auth only). It answers
	// with a page, never with a redirect: a redirect would stay cross-site and lose the cookie it has just set.
	a := e.do("GET", path, nil, header("Sec-Fetch-Site", "cross-site"))
	if a.status != http.StatusOK || a.header.Get("Location") != "" {
		t.Fatalf("first use: %d, Location %q", a.status, a.header.Get("Location"))
	}
	assertContinuePage(t, "auth", a, true, "Continue to CostMap")
	assertSecurityHeaders(t, "auth", a)
	cookies := (&http.Response{Header: a.header}).Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies = %v", cookies)
	}
	c := cookies[0]
	if c.Name != fmt.Sprintf("costmap_%d", e.srv.port) || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.Domain != "" {
		t.Fatalf("cookie attributes: %+v", c)
	}
	if c.Value == code || len(c.Value) < 26 {
		t.Fatal("the session secret must differ from the launch code and be long")
	}

	// Second use: refused, no cookie.
	b := e.do("GET", path, nil)
	if b.status != 403 || len(b.header.Values("Set-Cookie")) != 0 {
		t.Fatalf("code reuse: status %d, cookies %v", b.status, b.header.Values("Set-Cookie"))
	}
	// With the cookie the old link just leads to the page, without a new cookie and without a redirect.
	e.cookie = &http.Cookie{Name: c.Name, Value: c.Value}
	if a := e.do("GET", path, nil); a.status != http.StatusOK || len(a.header.Values("Set-Cookie")) != 0 || a.header.Get("Location") != "" {
		t.Fatalf("link with a session: %d", a.status)
	} else {
		assertContinuePage(t, "link with a session", a, true, "Continue to CostMap")
	}
	if a := e.do("GET", "/api/state", nil); a.status != 200 {
		t.Fatalf("session does not work: %d", a.status)
	}

	// The log has paths and statuses, never the code or the cookie.
	log := e.log.String()
	if strings.Contains(log, code) || strings.Contains(log, c.Value) || strings.Contains(log, "code=") {
		t.Fatalf("the log leaks the code or the session:\n%s", log)
	}
	if !strings.Contains(log, `costmap: "GET" "/auth" 200`) || !strings.Contains(log, `costmap: "GET" "/auth" 403`) {
		t.Fatalf("unexpected log:\n%s", log)
	}
}

func TestConcurrentAuthOnlyOneWins(t *testing.T) {
	e := newEnv(t)
	path := strings.TrimPrefix(e.link, e.base)
	results := make(chan int, 20)
	for i := 0; i < 20; i++ {
		go func() { results <- e.do("GET", path, nil).status }()
	}
	won := 0
	for i := 0; i < 20; i++ {
		if <-results == http.StatusOK {
			won++
		}
	}
	if won != 1 {
		t.Fatalf("%d requests exchanged the single-use code", won)
	}
}

func TestStaticFiles(t *testing.T) {
	e := newEnv(t).login()
	cases := []struct {
		path, ctype, body string
		status            int
	}{
		{"/", "text/html; charset=utf-8", "<!doctype html><title>CostMap</title>", 200},
		{"/app.js", "text/javascript; charset=utf-8", "console.log('costmap')", 200},
		{"/app.css", "text/css; charset=utf-8", "body{}", 200},
		{"/fonts/inter.woff2", "font/woff2", "font", 200},
		{"/fonts/secret.txt", "", "", 404},
		{"/fonts/missing.woff2", "", "", 404},
		{"/fonts/sub/deep.woff", "", "", 404},
		{"/fonts/..%2findex.html", "", "", 404},
		{"/fonts/", "", "", 404},
		{"/index.html", "", "", 404},
		{"/not-listed.html", "", "", 404},
		{"/app.js/", "", "", 404},
	}
	for _, c := range cases {
		a := e.do("GET", c.path, nil)
		if a.status != c.status {
			t.Errorf("%s: status %d, want %d", c.path, a.status, c.status)
			continue
		}
		assertSecurityHeaders(t, c.path, a)
		if c.status == 200 && (a.header.Get("Content-Type") != c.ctype || a.body != c.body) {
			t.Errorf("%s: %q %q", c.path, a.header.Get("Content-Type"), a.body)
		}
	}
	if a := e.do("HEAD", "/app.js", nil); a.status != 200 || a.body != "" {
		t.Errorf("HEAD /app.js: %d %q", a.status, a.body)
	}

	// Without Deps.Static the embedded page of package web is served.
	embedded := newEnv(t, func(e *env, d *Deps) { d.Static = nil }).login()
	for path, ctype := range map[string]string{"/": "text/html; charset=utf-8", "/app.js": "text/javascript; charset=utf-8", "/app.css": "text/css; charset=utf-8"} {
		if a := embedded.do("GET", path, nil); a.status != 200 || a.header.Get("Content-Type") != ctype {
			t.Errorf("embedded %s: %d %q", path, a.status, a.header.Get("Content-Type"))
		}
	}
}

// The event stream must outlive the write deadline that applies to every other route.
func TestEventStreamOutlivesWriteDeadline(t *testing.T) {
	e := newEnv(t, withTune(func(s *Server) {
		s.writeTimeout = 300 * time.Millisecond
		s.readTimeout = 300 * time.Millisecond
		s.keepAlive = 50 * time.Millisecond
	})).login()
	ch := e.stream()
	next(t, ch, "idle")
	time.Sleep(900 * time.Millisecond) // three write deadlines
	e.srv.broadcast("progress", map[string]string{"scope": "late"})
	if ev := next(t, ch, "progress"); !strings.Contains(ev.data, "late") {
		t.Fatalf("event = %+v", ev)
	}
}

func TestShutdownEndsStreamsAndScans(t *testing.T) {
	e := newEnv(t).login()
	e.aws.block = make(chan struct{})
	e.aws.entered = make(chan string, 1)
	id := e.addAccount(map[string]string{"provider": "aws", "name": "Prod", "aws_profile": "sandbox"})
	ch := e.stream()
	if a := e.do("POST", "/api/scan", `{}`); a.status != 202 {
		t.Fatalf("scan: %d", a.status)
	}
	<-e.aws.entered
	start := time.Now()
	e.shutdown()
	if d := time.Since(start); d > 4*time.Second {
		t.Fatalf("shutdown took %v", d)
	}
	for range ch { // the stream ends
	}
	if e.srv.scanRunning() {
		t.Fatal("scan still running after shutdown")
	}
	if len(e.store.LatestScans()) != 0 {
		t.Fatalf("a cancelled scan of %s was saved", id)
	}
}

// navigation makes a request look like a top-level navigation of a browser: a link, the address bar, a bookmark or
// a page that continues by itself. site is the Sec-Fetch-Site value.
func navigation(site string) reqOpt {
	return func(r *http.Request) {
		r.Header.Set("Sec-Fetch-Site", site)
		r.Header.Set("Sec-Fetch-Mode", "navigate")
		r.Header.Set("Sec-Fetch-Dest", "document")
		r.Header.Set("Sec-Fetch-User", "?1")
		r.Header.Set("Upgrade-Insecure-Requests", "1")
		r.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	}
}

// subresource makes a request look like a fetch() or a script tag of a page.
func subresource(site, mode, dest string) reqOpt {
	return func(r *http.Request) {
		r.Header.Set("Sec-Fetch-Site", site)
		r.Header.Set("Sec-Fetch-Mode", mode)
		r.Header.Set("Sec-Fetch-Dest", dest)
	}
}

// appPage is index.html of the test server (see newEnv).
const appPage = "<!doctype html><title>CostMap</title>"

var (
	metaRefresh = `<meta http-equiv="refresh" content="0; url=/">`
	linkToRoot  = regexp.MustCompile(`<a href="/">([^<]+)</a>`)
)

// assertContinuePage checks one of the small sign-in pages: HTML, no script, no style, no outside reference, and
// nothing in it that the strict Content-Security-Policy would block. refresh says whether the page must continue
// to / by itself; link is the text of its link to /, or "" when it must have none.
func assertContinuePage(t *testing.T, what string, a answer, refresh bool, link string) {
	t.Helper()
	if ct := a.header.Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Errorf("%s: content type %q", what, ct)
	}
	if a.header.Get("Location") != "" || a.status/100 == 3 {
		t.Errorf("%s: a redirect (status %d, Location %q)", what, a.status, a.header.Get("Location"))
	}
	if got := strings.Contains(a.body, metaRefresh); got != refresh {
		t.Errorf("%s: meta refresh present = %v, want %v:\n%s", what, got, refresh, a.body)
	}
	if strings.Count(a.body, "http-equiv") > 1 || (!refresh && strings.Contains(a.body, "http-equiv")) {
		t.Errorf("%s: unexpected http-equiv:\n%s", what, a.body)
	}
	m := linkToRoot.FindAllStringSubmatch(a.body, -1)
	switch {
	case link == "" && len(m) != 0:
		t.Errorf("%s: has a link, want none:\n%s", what, a.body)
	case link != "" && (len(m) != 1 || m[0][1] != link):
		t.Errorf("%s: links %v, want one %q link to /:\n%s", what, m, link, a.body)
	}
	// The one other reference is the empty icon, which fetches nothing: without it the browser asks for
	// /favicon.ico, is refused, and logs an error. The policy must allow it, or the browser logs that instead.
	if !strings.Contains(CSP, "img-src 'self' data:") || a.header.Get("Content-Security-Policy") != CSP {
		t.Errorf("%s: the policy does not allow the empty icon: %q", what, a.header.Get("Content-Security-Policy"))
	}
	if strings.Count(a.body, iconLink) != 1 || !strings.Contains(a.body, iconLink+"\n") {
		t.Errorf("%s: the page does not have the empty icon link once:\n%s", what, a.body)
	}
	rest := strings.Replace(a.body, iconLink, "", 1)
	if strings.Count(rest, "href=") != len(m) || strings.Contains(rest, "src=") {
		t.Errorf("%s: a reference other than the link to / and the empty icon:\n%s", what, a.body)
	}
	lower := strings.ToLower(rest)
	for _, banned := range []string{"<script", "<style", "style=", "onclick", "onload", "javascript:", "<form", "<iframe", "<img", "<link", "http://", "https://", "code="} {
		if strings.Contains(lower, banned) {
			t.Errorf("%s: the page contains %q:\n%s", what, banned, a.body)
		}
	}
	if !strings.HasPrefix(a.body, "<!doctype html>") {
		t.Errorf("%s: not an HTML document:\n%s", what, a.body)
	}
}

// The sequence a real browser sends when the launch link is opened from another page or program (a web terminal,
// a chat tool, an IDE): the navigation to /auth is cross-site, and so would be a redirect that follows it, on
// which the browser does not send a SameSite=Strict cookie. /auth therefore answers with a page; the navigation
// that page starts is same-origin and carries the cookie.
func TestSignInFromAnotherSiteInARealBrowser(t *testing.T) {
	e := newEnv(t)
	path := strings.TrimPrefix(e.link, e.base)

	// 1. Cross-site navigation to the launch link. The browser has no cookie yet.
	a := e.do("GET", path, nil, navigation("cross-site"))
	if a.status != http.StatusOK {
		t.Fatalf("/auth: status %d: %s", a.status, a.body)
	}
	assertSecurityHeaders(t, "/auth", a)
	assertContinuePage(t, "/auth", a, true, "Continue to CostMap")
	cookies := (&http.Response{Header: a.header}).Cookies()
	if len(cookies) != 1 || cookies[0].SameSite != http.SameSiteStrictMode || !cookies[0].HttpOnly || cookies[0].Path != "/" {
		t.Fatalf("cookies = %+v", cookies)
	}
	jar := &http.Cookie{Name: cookies[0].Name, Value: cookies[0].Value}
	if strings.Contains(a.body, jar.Value) {
		t.Fatal("the sign-in page contains the session secret")
	}

	// What the old redirect led to: the browser follows it as part of the cross-site navigation and withholds
	// the Strict cookie. Even that request does not get the bare error any more: it gets the "Continue" page.
	old := e.do("GET", "/", nil, navigation("cross-site"))
	if old.status != http.StatusOK || strings.Contains(old.body, "Cross-site requests are not allowed") {
		t.Fatalf("cross-site / without the cookie: %d %s", old.status, old.body)
	}
	assertContinuePage(t, "cross-site / without the cookie", old, false, "Continue")

	// 2. The page continues to / (meta refresh or the link): a same-origin navigation, so the cookie is sent.
	e.cookie = jar
	b := e.do("GET", "/", nil, navigation("same-origin"))
	if b.status != http.StatusOK || b.body != appPage || b.header.Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("/ after sign-in: %d %q", b.status, b.body)
	}
	assertSecurityHeaders(t, "/", b)

	// 3. The page loads its files and calls the API, same-origin, with the cookie.
	if c := e.do("GET", "/app.js", nil, subresource("same-origin", "no-cors", "script")); c.status != http.StatusOK {
		t.Fatalf("/app.js: %d", c.status)
	}
	c := e.do("GET", "/api/state", nil, subresource("same-origin", "cors", "empty"))
	if c.status != http.StatusOK {
		t.Fatalf("/api/state: %d %s", c.status, c.body)
	}
	var st stateView
	c.json(t, &st)
	if st.Version != "1.0.0-test" {
		t.Fatalf("state = %+v", st)
	}
	if w := e.do("PUT", "/api/settings", `{"metrics":"cost"}`, subresource("same-origin", "cors", "empty"), header("Origin", e.base)); w.status != http.StatusOK {
		t.Fatalf("same-origin write: %d %s", w.status, w.body)
	}

	// The browser's own launch (costmap opens the link itself) has Sec-Fetch-Site "none" and works the same way.
	e2 := newEnv(t)
	a2 := e2.do("GET", strings.TrimPrefix(e2.link, e2.base), nil, navigation("none"))
	if a2.status != http.StatusOK || len(a2.header.Values("Set-Cookie")) != 1 {
		t.Fatalf("typed launch link: %d", a2.status)
	}
	assertContinuePage(t, "typed launch link", a2, true, "Continue to CostMap")

	// No response of the flow is a redirect, and the log has no code and no cookie.
	log := e.log.String()
	if strings.Contains(log, " 30") || strings.Contains(log, jar.Value) || strings.Contains(log, "code=") {
		t.Fatalf("log:\n%s", log)
	}
}

// A top-level navigation to / never gets the bare "Cross-site requests are not allowed." error: arriving
// cross-site it gets a page with a same-origin "Continue" link (a cookie may exist, the browser just did not send
// it), and without a session it gets the text that says how to get a new link. The API keeps the strict rules.
func TestNavigationToThePageIsNeverABareError(t *testing.T) {
	e := newEnv(t).login()
	bare := "Cross-site requests are not allowed."

	// Signed in, arriving from another site or from another local port. Whether the cookie came along or not
	// (a browser withholds it; this client sends it), the answer is the page with the link and no data.
	for _, site := range []string{"cross-site", "same-site"} {
		for _, withCookie := range []bool{true, false} {
			opts := []reqOpt{navigation(site)}
			if !withCookie {
				opts = append(opts, noCookie())
			}
			a := e.do("GET", "/", nil, opts...)
			what := fmt.Sprintf("%s navigation, cookie sent %v", site, withCookie)
			if a.status != http.StatusOK || strings.Contains(a.body, bare) {
				t.Fatalf("%s: %d %s", what, a.status, a.body)
			}
			assertSecurityHeaders(t, what, a)
			assertContinuePage(t, what, a, false, "Continue")
			if a.body == appPage || len(a.header.Values("Set-Cookie")) != 0 {
				t.Fatalf("%s: the application page or a cookie was served: %s", what, a.body)
			}
		}
	}
	// The link of that page: same-origin, with the cookie. The application page.
	if a := e.do("GET", "/", nil, navigation("same-origin")); a.status != http.StatusOK || a.body != appPage {
		t.Fatalf("continue with a session: %d %s", a.status, a.body)
	}

	// The same link in a browser that is not signed in (no cookie, or the cookie of an earlier run): the text that
	// says how to get a new link, and no link that would only lead back here.
	for name, opts := range map[string][]reqOpt{
		"same-origin, no cookie": {navigation("same-origin"), noCookie()},
		"typed, no cookie":       {navigation("none"), noCookie()},
		"typed, old cookie":      {navigation("none"), noCookie(), header("Cookie", fmt.Sprintf("costmap_%d=AAAAAAAAAAAAAAAAAAAAAAAAAA", e.srv.port))},
	} {
		a := e.do("GET", "/", nil, opts...)
		if a.status != http.StatusUnauthorized || strings.Contains(a.body, bare) {
			t.Fatalf("%s: %d %s", name, a.status, a.body)
		}
		assertSecurityHeaders(t, name, a)
		assertContinuePage(t, name, a, false, "")
		for _, want := range []string{"This browser is not signed in.", "start CostMap again to get a new link"} {
			if !strings.Contains(a.body, want) {
				t.Errorf("%s: the page lacks %q:\n%s", name, want, a.body)
			}
		}
	}

	// Everything that is not a top-level GET navigation to / keeps the strict rules, signed in or not.
	strict := []struct {
		name, method, path string
		body               any
		opts               []reqOpt
		status             int
		code               string
	}{
		{"cross-site navigation to the API", "GET", "/api/state", nil, []reqOpt{navigation("cross-site")}, 403, "forbidden"},
		{"same-site navigation to the API", "GET", "/api/view", nil, []reqOpt{navigation("same-site")}, 403, "forbidden"},
		{"cross-site navigation to the export", "GET", "/api/export?format=csv", nil, []reqOpt{navigation("cross-site")}, 403, "forbidden"},
		{"cross-site fetch of the API", "GET", "/api/state", nil, []reqOpt{subresource("cross-site", "cors", "empty")}, 403, "forbidden"},
		{"cross-site no-cors fetch of the API", "GET", "/api/view", nil, []reqOpt{subresource("cross-site", "no-cors", "empty")}, 403, "forbidden"},
		{"cross-site write", "POST", "/api/scan", `{}`, []reqOpt{subresource("cross-site", "cors", "empty"), header("Origin", "https://evil.example")}, 403, "forbidden"},
		{"cross-site form post to /", "POST", "/", `{}`, []reqOpt{navigation("cross-site"), header("Origin", "https://evil.example")}, 403, ""},
		{"cross-site script tag for app.js", "GET", "/app.js", nil, []reqOpt{subresource("cross-site", "no-cors", "script")}, 403, ""},
		{"cross-site navigation to app.js", "GET", "/app.js", nil, []reqOpt{navigation("cross-site")}, 403, ""},
		{"cross-site frame of /", "GET", "/", nil, []reqOpt{subresource("cross-site", "navigate", "iframe")}, 403, ""},
		{"cross-site fetch of /", "GET", "/", nil, []reqOpt{subresource("cross-site", "no-cors", "empty")}, 403, ""},
		{"cross-site image of /", "GET", "/", nil, []reqOpt{subresource("cross-site", "no-cors", "image")}, 403, ""},
		{"cross-site HEAD of /", "HEAD", "/", nil, []reqOpt{navigation("cross-site")}, 403, ""},
		{"API without a cookie, same-origin navigation", "GET", "/api/state", nil, []reqOpt{navigation("same-origin"), noCookie()}, 401, "unauthorized"},
		{"script without a cookie", "GET", "/app.js", nil, []reqOpt{subresource("same-origin", "no-cors", "script"), noCookie()}, 401, ""},
	}
	for _, c := range strict {
		a := e.do(c.method, c.path, c.body, c.opts...)
		if a.status != c.status {
			t.Errorf("%s: status %d, want %d (%s)", c.name, a.status, c.status, a.body)
			continue
		}
		assertSecurityHeaders(t, c.name, a)
		if c.code != "" {
			if got := a.errCode(t); got != c.code {
				t.Errorf("%s: error code %q, want %q", c.name, got, c.code)
			}
		}
		if strings.Contains(a.body, "Continue") || strings.Contains(a.body, "http-equiv") || strings.Contains(a.body, "<html") || a.body == appPage {
			t.Errorf("%s: got a page instead of a refusal: %s", c.name, a.body)
		}
	}
	// The 401 of the API says the same as the page of the browser.
	a := e.do("GET", "/api/state", nil, noCookie())
	var ae apiError
	a.json(t, &ae)
	if ae.Message != NotSignedIn+" "+SessionLost {
		t.Errorf("401 message = %q", ae.Message)
	}
	// None of this changed anything.
	if st := e.state(); len(st.Accounts) != 0 || st.Settings.Metrics != "all" {
		t.Fatalf("state changed: %+v", st)
	}
}

// The launch link followed a second time from another page: the code is used up, but this browser may be signed
// in (its cookie is not sent on a cross-site navigation), so the page offers the way on. Without fetch metadata,
// or typed, the answer stays the refusal.
func TestUsedLaunchLink(t *testing.T) {
	e := newEnv(t)
	path := strings.TrimPrefix(e.link, e.base)
	first := e.do("GET", path, nil, navigation("cross-site"))
	cookies := (&http.Response{Header: first.header}).Cookies()
	if first.status != http.StatusOK || len(cookies) != 1 {
		t.Fatalf("first use: %d", first.status)
	}

	a := e.do("GET", path, nil, navigation("cross-site"))
	if a.status != http.StatusForbidden || len(a.header.Values("Set-Cookie")) != 0 {
		t.Fatalf("second use: %d, cookies %v", a.status, a.header.Values("Set-Cookie"))
	}
	assertSecurityHeaders(t, "second use", a)
	assertContinuePage(t, "second use", a, false, "Continue to CostMap")
	if !strings.Contains(a.body, "This link was already used or is not valid.") || !strings.Contains(a.body, "Start CostMap again to get a new link.") {
		t.Errorf("second use: %s", a.body)
	}
	// Following that link is a same-origin navigation: with the cookie of the first use it is the application.
	e.cookie = &http.Cookie{Name: cookies[0].Name, Value: cookies[0].Value}
	if b := e.do("GET", "/", nil, navigation("same-origin")); b.status != http.StatusOK || b.body != appPage {
		t.Fatalf("continue: %d %s", b.status, b.body)
	}
	e.cookie = nil

	// Typed into the address bar of a browser without a cookie: no link, it would lead nowhere.
	b := e.do("GET", path, nil, navigation("none"))
	if b.status != http.StatusForbidden {
		t.Fatalf("typed: %d", b.status)
	}
	assertContinuePage(t, "typed", b, false, "")
	// A client that is not a browser gets the plain text.
	c := e.do("GET", path, nil)
	if c.status != http.StatusForbidden || !strings.HasPrefix(c.header.Get("Content-Type"), "text/plain") ||
		c.body != "CostMap: This link was already used or is not valid. Start CostMap again to get a new link.\n" {
		t.Fatalf("plain: %d %q", c.status, c.body)
	}
	// A wrong code never yields a cookie, whatever the request looks like.
	for _, opts := range [][]reqOpt{{navigation("cross-site")}, {navigation("same-origin")}, {navigation("none")}, nil} {
		if d := e.do("GET", "/auth?code=wrong", nil, opts...); d.status != http.StatusForbidden || len(d.header.Values("Set-Cookie")) != 0 || strings.Contains(d.body, "http-equiv") {
			t.Fatalf("wrong code: %d %s", d.status, d.body)
		}
	}
}
