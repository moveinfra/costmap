// Package server is CostMap's local web server: the page, its JSON API and the event stream of a running scan.
//
// It listens on 127.0.0.1 only and treats every request as hostile until proven otherwise: exact Host allow-list
// (DNS rebinding), cross-origin protection plus a Sec-Fetch-Site rule (other local ports are "same-site"), JSON-only
// writes, a single-use code in the launch link that is exchanged for an HttpOnly SameSite=Strict session cookie, a
// strict Content-Security-Policy on every response and no CORS headers at all. Request bodies and secrets are never
// logged; the request log has method, path and status only.
//
// Signing in never redirects. A browser that follows the launch link from another page or program marks the whole
// redirect chain as cross-site and does not send a SameSite=Strict cookie on it, so a redirect from /auth to / would
// arrive without the cookie that /auth has just set. /auth therefore answers with a small page that continues to /
// by itself (meta refresh) and with a link; that next navigation starts from CostMap's own page and is same-origin.
// For the same reason a top-level navigation to / that arrives cross-site, where a cookie may exist but was not
// sent, gets a page with a "Continue" link instead of an error. Every other route keeps the strict rules.
package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moveinfra/costmap/internal/advice"
	"github.com/moveinfra/costmap/internal/edition"
	"github.com/moveinfra/costmap/internal/fx"
	"github.com/moveinfra/costmap/internal/gcp"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
	"github.com/moveinfra/costmap/internal/store"
	"github.com/moveinfra/costmap/web"
)

// CSP is the Content-Security-Policy sent with every response.
const CSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; " +
	"base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// MaxBody is the largest request body the server reads.
const MaxBody = 1 << 16

const loopback = "127.0.0.1"

// AdvisorAPI is the AI advisor as the server uses it: the Advisor of the edition, nil when there is none.
type AdvisorAPI = advice.API

// Deps is everything the server needs from the rest of the program.
type Deps struct {
	Store     *store.Store
	Providers map[string]provider.Provider // by provider id
	// Edition answers everything plan-related: the plan and its account limit, the AI advisor (Edition.Advisor,
	// nil when there is none) and the licence routes. Nil means the open edition (edition.NewOpen).
	Edition     edition.Edition
	Rates       func(ctx context.Context) fx.Rates
	AWSProfiles func() ([]string, error)
	// App is true when the page runs inside the Mac app, which offers the automatic ways of connecting an account
	// (AWSSetup, GCPLogin). In a browser the page offers the manual way only.
	App bool
	// AWSSetup creates the read-only access of an AWS account from the page (POST /api/aws/setup/*). Nil (the
	// demo) answers those routes with 404.
	AWSSetup AWSSetupAPI
	Policy   string // contents of docs/iam-policy.json
	// GCPPermissions is the contents of docs/gcp-permissions.json (the read-only custom role for Google Cloud).
	GCPPermissions string
	// GCPProjects lists the Google Cloud projects the Application Default Credentials can see (GET
	// /api/gcp/projects), for the project picker of the automatic way; nil (a browser, the demo) answers 404.
	GCPProjects func(ctx context.Context) ([]gcp.ProjectInfo, error)
	// GCPLogin runs "gcloud auth application-default login" for the page (POST /api/gcp/login starts it, GET
	// reports it); nil in the demo, where the routes answer 404. *gcp.Login.
	GCPLogin GCPLoginAPI
	Version  string
	Now      func() time.Time

	// CheckSecrets holds tokens that are being checked (POST /api/accounts/check) in memory, so that an unverified
	// token never reaches the keychain or the secrets file. The same value's Get must be the secret function of the
	// providers that take tokens: upcloud.New(cs.Get). Nil falls back to parking the token in the secret store for
	// the duration of the check.
	CheckSecrets *CheckSecrets

	// OnScan, when set, is called with every finished scan before it is saved (the place for findings.Annotate).
	OnScan func(*model.Scan)
	// Static holds index.html, app.js, app.css and optionally fonts/. Nil means the embedded page, web.FS.
	Static fs.FS
	// Checked says, for the scans the findings tab shows, which findings rules had the data they need and which
	// did not (findings.CheckedFor). Nil means both lists of GET /api/findings are empty.
	Checked func(scans []*model.Scan) (checked, notChecked []string)
}

// Server is the local web server. Create it with New, then call Listen and Serve.
type Server struct {
	d Deps

	ln         net.Listener
	port       int
	hosts      map[string]bool
	cookieName string
	session    string
	cop        *http.CrossOriginProtection
	routes     http.Handler // the API and the page, without the security layer; only Get reaches it directly
	handler    http.Handler // routes behind the security layer: what the listener serves

	authMu sync.Mutex
	code   string // single-use; empty once exchanged

	cfgMu sync.Mutex // serialises read-modify-write of the config

	scanMu sync.Mutex // guards run, subs and lastFail
	run    *scanRun
	// lastFail holds, per account, the message of its last scan when that scan failed. It is kept in memory only:
	// after a restart the page shows the last stored scan, as before.
	lastFail map[string]string
	subs     map[chan sseEvent]struct{}

	ratesMu sync.Mutex
	rates   fx.Rates
	ratesAt time.Time

	logMu sync.Mutex
	logw  io.Writer

	done     chan struct{} // closed when Serve begins to shut down
	doneOnce sync.Once

	readHeaderTimeout, readTimeout, writeTimeout, idleTimeout time.Duration
	keepAlive                                                 time.Duration
	advisorRunTimeout                                         time.Duration
}

// New returns a server that is not listening yet.
func New(d Deps) *Server {
	if d.Edition == nil {
		d.Edition = edition.NewOpen()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Static == nil {
		d.Static = web.FS
	}
	s := &Server{
		d:                 d,
		subs:              map[chan sseEvent]struct{}{},
		logw:              os.Stderr,
		done:              make(chan struct{}),
		cop:               http.NewCrossOriginProtection(),
		readHeaderTimeout: 5 * time.Second,
		readTimeout:       15 * time.Second,
		writeTimeout:      60 * time.Second,
		idleTimeout:       120 * time.Second,
		keepAlive:         15 * time.Second,
		advisorRunTimeout: advisorRunTimeout,
	}
	s.routes = s.newRoutes()
	s.handler = s.guard(s.routes)
	return s
}

// Listen binds the server. addr must be "127.0.0.1:<port>"; port 0 picks a free one. Any other address is refused.
// It returns the one-time link to open in the browser.
func (s *Server) Listen(addr string) (url string, err error) {
	if s.d.Store == nil {
		return "", errors.New("server: no store configured")
	}
	if s.ln != nil {
		return "", errors.New("server: already listening")
	}
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("server: listen address %q: %w", addr, err)
	}
	if host != loopback {
		return "", fmt.Errorf("server: refusing to listen on %q: CostMap serves on %s only", host, loopback)
	}
	if p, err := strconv.ParseUint(portText, 10, 16); err != nil || strconv.FormatUint(p, 10) != portText {
		return "", fmt.Errorf("server: listen address %q: the port must be a number from 0 to 65535", addr)
	}
	ln, err := net.Listen("tcp4", net.JoinHostPort(loopback, portText))
	if err != nil {
		return "", fmt.Errorf("server: listen on %s: %w", addr, err)
	}
	tcp, ok := ln.Addr().(*net.TCPAddr)
	if !ok || !tcp.IP.Equal(net.IPv4(127, 0, 0, 1)) {
		_ = ln.Close()
		return "", fmt.Errorf("server: the listener is bound to %s, not to %s; refusing to serve", ln.Addr(), loopback)
	}
	s.ln = ln
	s.port = tcp.Port
	s.hosts = map[string]bool{
		fmt.Sprintf("%s:%d", loopback, s.port): true,
		fmt.Sprintf("localhost:%d", s.port):    true,
	}
	s.cookieName = fmt.Sprintf("costmap_%d", s.port)
	s.session = rand.Text() // 130 bits
	s.authMu.Lock()
	s.code = rand.Text()
	code := s.code
	s.authMu.Unlock()
	return fmt.Sprintf("http://%s:%d/auth?code=%s", loopback, s.port, code), nil
}

// Serve answers requests until ctx is cancelled, then stops a running scan and shuts down. It returns nil after a
// shutdown asked for through ctx.
func (s *Server) Serve(ctx context.Context) error {
	if s.ln == nil {
		return errors.New("server: Serve called before Listen")
	}
	srv := &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: s.readHeaderTimeout,
		ReadTimeout:       s.readTimeout,
		WriteTimeout:      s.writeTimeout,
		IdleTimeout:       s.idleTimeout,
		MaxHeaderBytes:    1 << 16,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(s.ln) }()

	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-errc:
	}
	s.doneOnce.Do(func() { close(s.done) }) // ends the event streams
	finished := s.cancelScan()

	shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shut); err != nil {
		_ = srv.Close()
	}
	if finished != nil {
		select {
		case <-finished:
		case <-shut.Done():
		}
	}
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		return fmt.Errorf("server: %w", serveErr)
	}
	return nil
}

// statusWriter remembers the status code for the request log.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach Flush and SetWriteDeadline of the real writer.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// logLine writes one line to the server log. The caller keeps secrets out of msg.
func (s *Server) logLine(msg string) {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	if s.logw == nil {
		return
	}
	fmt.Fprintf(s.logw, "costmap: %s\n", msg)
}

// logRequest writes one line: method, path and status. Never the query (it may hold the launch code), never headers
// or bodies.
func (s *Server) logRequest(r *http.Request, status int) {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	if s.logw == nil {
		return
	}
	method := r.Method
	if len(method) > 16 {
		method = method[:16]
	}
	path := r.URL.Path
	if len(path) > 200 {
		path = path[:200]
	}
	fmt.Fprintf(s.logw, "costmap: %q %q %d\n", method, path, status)
}

func setSecurityHeaders(h http.Header) {
	h.Set("Content-Security-Policy", CSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
}

func isAPI(r *http.Request) bool {
	return strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/api"
}

// Texts of the sign-in pages and of the 401 answers. The local page (web/app.js) shows NotSignedIn and SessionLost
// word for word when its session is gone; a test in package web keeps the two in step.
const (
	// NotSignedIn is the first sentence a browser without a valid session cookie gets.
	NotSignedIn = "This browser is not signed in."
	// SessionLost says how to get a session.
	SessionLost = "The link CostMap printed works once: open it if it has not been used yet, otherwise stop CostMap " +
		"(Ctrl+C) and start CostMap again to get a new link."

	linkUsed = "This link was already used or is not valid."
	newLink  = "Start CostMap again to get a new link."
)

// iconLink is the empty icon of every HTML page of the server and of index.html.
const iconLink = `<link rel="icon" href="data:,">`

// signInPage writes one of the small HTML pages of the sign-in flow. It has no script and no style, so the strict
// Content-Security-Policy holds for it as for every other response. refresh makes the browser continue to / by
// itself; link adds a visible link with the given text for a browser that does not. All text is fixed: nothing
// from the request is put into the page.
func signInPage(w http.ResponseWriter, status int, refresh bool, link string, paragraphs ...string) {
	var b strings.Builder
	b.WriteString("<!doctype html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n")
	b.WriteString("<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n")
	// An empty icon: without it the browser asks for /favicon.ico, which this browser is not signed in for, and
	// logs the refusal as an error. The policy allows data: images; nothing is fetched.
	b.WriteString(iconLink + "\n")
	if refresh {
		b.WriteString("<meta http-equiv=\"refresh\" content=\"0; url=/\">\n")
	}
	b.WriteString("<title>CostMap</title>\n</head>\n<body>\n")
	for _, p := range paragraphs {
		b.WriteString("<p>" + html.EscapeString(p) + "</p>\n")
	}
	if link != "" {
		b.WriteString("<p><a href=\"/\">" + html.EscapeString(link) + "</a></p>\n")
	}
	b.WriteString("</body>\n</html>\n")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, b.String())
}

// isNavigation reports whether r is a top-level navigation of a browser: the address bar, a link, a bookmark or a
// page that continues by itself. Scripts, images, frames and fetch() calls are not.
func isNavigation(r *http.Request) bool {
	return r.Method == http.MethodGet && r.Header.Get("Sec-Fetch-Mode") == "navigate" &&
		r.Header.Get("Sec-Fetch-Dest") == "document"
}

// crossSite reports whether the browser says the request was started by another site or by another local port.
// "none" is a typed address or a bookmark; a client that sends no fetch metadata is not a browser page.
func crossSite(r *http.Request) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	return site != "" && site != "same-origin" && site != "none"
}

// reject answers a request the guard refuses: JSON for the API, plain text otherwise.
func reject(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	if isAPI(r) {
		fail(w, status, code, message)
		return
	}
	plain(w, status, message)
}

func plain(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, message+"\n")
}

// guard is the security layer in front of every route. The order of the checks is fixed: Host (403), cross-origin
// (403), Sec-Fetch-Site (403, or the "Continue" page for a navigation to /), method (405), content type (415),
// session cookie (401).
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w := &statusWriter{ResponseWriter: rw}
		defer func() {
			if p := recover(); p != nil {
				if p == http.ErrAbortHandler {
					panic(p)
				}
				if w.status == 0 {
					reject(w, r, http.StatusInternalServerError, "failed", "Internal error.")
				}
			}
			status := w.status
			if status == 0 {
				status = http.StatusOK
			}
			s.logRequest(r, status)
		}()
		setSecurityHeaders(w.Header())

		if !s.hosts[r.Host] {
			reject(w, r, http.StatusForbidden, "forbidden", "This address is not served by CostMap.")
			return
		}
		if err := s.cop.Check(r); err != nil {
			reject(w, r, http.StatusForbidden, "forbidden", "Cross-origin requests are not allowed.")
			return
		}
		// Another program on a different local port is "same-site" for cookies, so SameSite alone is not enough.
		// Browsers send Sec-Fetch-Site to 127.0.0.1; "none" is a typed address or a bookmark. Only the launch link
		// may arrive from elsewhere (a click in a web-based terminal).
		if crossSite(r) && !(r.URL.Path == "/auth" && r.Method == http.MethodGet) {
			if r.URL.Path == "/" && isNavigation(r) {
				// A person followed a link to the page from somewhere else. The browser withholds a
				// SameSite=Strict cookie on such a navigation, so whether this browser is signed in cannot be
				// known here. The page has no data; its link starts a same-origin navigation, which carries the
				// cookie when there is one and gets the "not signed in" page when there is none.
				signInPage(w, http.StatusOK, false, "Continue",
					"CostMap was opened from another page or program. Continue to open it in this browser.")
				return
			}
			reject(w, r, http.StatusForbidden, "forbidden", "Cross-site requests are not allowed.")
			return
		}
		switch r.Method {
		case http.MethodGet, http.MethodHead:
		case http.MethodPost, http.MethodPut, http.MethodDelete:
			mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil || mt != "application/json" {
				reject(w, r, http.StatusUnsupportedMediaType, "bad_request", "Content-Type must be application/json.")
				return
			}
		default:
			w.Header().Set("Allow", "GET, HEAD, POST, PUT, DELETE")
			reject(w, r, http.StatusMethodNotAllowed, "bad_request", "Method not allowed.")
			return
		}
		if r.URL.Path != "/auth" && !s.hasSession(r) {
			switch {
			case isAPI(r):
				fail(w, http.StatusUnauthorized, "unauthorized", NotSignedIn+" "+SessionLost)
			case r.URL.Path == "/" && isNavigation(r):
				// Same-origin or typed, so a cookie would have been sent: there is none, or it is from an earlier
				// run. A "Continue" link would only lead back here.
				signInPage(w, http.StatusUnauthorized, false, "", "CostMap: "+NotSignedIn, SessionLost)
			default:
				plain(w, http.StatusUnauthorized, "CostMap: "+NotSignedIn+" "+SessionLost)
			}
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, MaxBody)
		next.ServeHTTP(w, r)
	})
}

func (s *Server) hasSession(r *http.Request) bool {
	c, err := r.Cookie(s.cookieName)
	if err != nil || s.session == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(c.Value), []byte(s.session)) == 1
}

// signedIn answers a successful /auth: a page that continues to / by itself and with a link. It is not a redirect,
// see the package comment.
func signedIn(w http.ResponseWriter) {
	signInPage(w, http.StatusOK, true, "Continue to CostMap", "CostMap: this browser is signed in.")
}

// auth exchanges the single-use code of the launch link for the session cookie.
func (s *Server) auth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet { // a HEAD probe must not use up the code
		w.Header().Set("Allow", "GET")
		plain(w, http.StatusMethodNotAllowed, "Method not allowed.")
		return
	}
	if s.hasSession(r) {
		signedIn(w) // the old link in a signed-in browser just leads to the page, without a new cookie
		return
	}
	got := r.URL.Query().Get("code")
	s.authMu.Lock()
	ok := s.code != "" && got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(s.code)) == 1
	if ok {
		s.code = ""
	}
	s.authMu.Unlock()
	if !ok {
		switch {
		case crossSite(r) && isNavigation(r):
			// The link was followed a second time from another page or program. This browser may well be signed
			// in from the first time: its cookie is not sent on a cross-site navigation. Offer the way on.
			signInPage(w, http.StatusForbidden, false, "Continue to CostMap",
				"CostMap: "+linkUsed, "If this browser is already signed in, continue. Otherwise: "+newLink)
		case isNavigation(r):
			signInPage(w, http.StatusForbidden, false, "", "CostMap: "+linkUsed, newLink)
		default:
			plain(w, http.StatusForbidden, "CostMap: "+linkUsed+" "+newLink)
		}
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: s.cookieName, Value: s.session, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
	signedIn(w)
}

func (s *Server) newRoutes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/auth", s.auth)
	mux.HandleFunc("GET /{$}", s.static("index.html"))
	mux.HandleFunc("GET /app.js", s.static("app.js"))
	mux.HandleFunc("GET /app.css", s.static("app.css"))
	mux.HandleFunc("GET /fonts/{name}", s.font)

	mux.HandleFunc("GET /api/state", s.getState)
	mux.HandleFunc("POST /api/accounts/check", s.checkAccount)
	mux.HandleFunc("POST /api/accounts", s.createAccount)
	mux.HandleFunc("DELETE /api/accounts/{id}", s.deleteAccount)
	mux.HandleFunc("POST /api/scan", s.postScan)
	mux.HandleFunc("POST /api/scan/cancel", s.postCancel)
	mux.HandleFunc("GET /api/events", s.events)
	mux.HandleFunc("GET /api/view", s.getView)
	mux.HandleFunc("GET /api/resource", s.getResource)
	mux.HandleFunc("GET /api/compare", s.getCompare)
	mux.HandleFunc("GET /api/history", s.getHistory)
	mux.HandleFunc("GET /api/findings", s.getFindings)
	mux.HandleFunc("GET /api/gaps", s.getGaps)
	mux.HandleFunc("GET /api/export", s.getExport)
	mux.HandleFunc("PUT /api/settings", s.putSettings)
	mux.HandleFunc("GET /api/policy", s.getPolicy)
	mux.HandleFunc("POST /api/license", s.postLicense)
	mux.HandleFunc("DELETE /api/license", s.deleteLicense)
	mux.HandleFunc("GET /api/advisor/preview", s.advisorPreview)
	mux.HandleFunc("POST /api/advisor/run", s.advisorRun)
	mux.HandleFunc("GET /api/advisor/resource/preview", s.advisorResourcePreview)
	mux.HandleFunc("POST /api/advisor/resource", s.advisorResourceRun)
	mux.HandleFunc("POST /api/data/delete", s.deleteData)
	mux.HandleFunc("PUT /api/accounts/{id}", s.updateAccount)
	mux.HandleFunc("GET /api/billed", s.getBilled)
	mux.HandleFunc("GET /api/report", s.getReport)
	mux.HandleFunc("GET /api/gcp/login", s.gcpLoginStatus)
	mux.HandleFunc("POST /api/gcp/login", s.gcpLoginStart)
	mux.HandleFunc("GET /api/gcp/projects", s.gcpProjects)
	s.awsSetupRoutes(mux)

	// The mux answers unknown paths and wrong methods in plain text; the API promises JSON.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := mux.Handler(r); pattern == "" && isAPI(r) {
			fail(w, http.StatusNotFound, "not_found", "No such API route.")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

var staticTypes = map[string]string{
	".html":  "text/html; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".woff2": "font/woff2",
	".woff":  "font/woff",
	".ttf":   "font/ttf",
	".otf":   "font/otf",
}

func (s *Server) static(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { s.serveFile(w, r, name) }
}

func (s *Server) font(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" || strings.HasPrefix(name, ".") || strings.ContainsAny(name, `/\`) {
		plain(w, http.StatusNotFound, "Not found.")
		return
	}
	s.serveFile(w, r, "fonts/"+name)
}

func (s *Server) serveFile(w http.ResponseWriter, r *http.Request, name string) {
	ext := ""
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		ext = strings.ToLower(name[i:])
	}
	ctype, known := staticTypes[ext]
	if !known || !fs.ValidPath(name) {
		plain(w, http.StatusNotFound, "Not found.")
		return
	}
	b, err := fs.ReadFile(s.d.Static, name)
	if err != nil {
		plain(w, http.StatusNotFound, "Not found.")
		return
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(b)
	}
}
