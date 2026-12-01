package gcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// api is one Google API CostMap reads. Its base URL comes from endpoints; its name is what a gap tells the user to
// enable.
type api int

const (
	apiCompute api = iota
	apiSQL
	apiStorage
	apiContainer
	apiMonitoring
	apiBilling
	apiCRM
	apiUserinfo
	apiGKEBackup
	apiRun
)

// apiNames are the names of the APIs as the Google Cloud console lists them under "APIs & Services".
var apiNames = map[api]string{
	apiCompute:    "Compute Engine API",
	apiSQL:        "Cloud SQL Admin API",
	apiStorage:    "Cloud Storage JSON API",
	apiContainer:  "Kubernetes Engine API",
	apiMonitoring: "Cloud Monitoring API",
	apiBilling:    "Cloud Billing API",
	apiCRM:        "Cloud Resource Manager API",
	apiUserinfo:   "Google sign-in (userinfo)",
	apiGKEBackup:  "Backup for GKE API",
	apiRun:        "Cloud Run Admin API",
}

// serviceAPIs maps the service name Google puts into a SERVICE_DISABLED error to the API.
var serviceAPIs = map[string]api{
	"compute.googleapis.com":              apiCompute,
	"sqladmin.googleapis.com":             apiSQL,
	"storage.googleapis.com":              apiStorage,
	"storage-api.googleapis.com":          apiStorage,
	"storage-component.googleapis.com":    apiStorage,
	"container.googleapis.com":            apiContainer,
	"monitoring.googleapis.com":           apiMonitoring,
	"cloudbilling.googleapis.com":         apiBilling,
	"cloudresourcemanager.googleapis.com": apiCRM,
	"gkebackup.googleapis.com":            apiGKEBackup,
	"run.googleapis.com":                  apiRun,
}

// endpoints are the base URLs of the APIs, without a trailing slash. Tests point them at an httptest server.
type endpoints struct {
	Compute, SQL, Storage, Container, Monitoring, Billing, CRM, Userinfo, GKEBackup, Run string
}

var defaultEndpoints = endpoints{
	Compute:    "https://compute.googleapis.com/compute/v1",
	SQL:        "https://sqladmin.googleapis.com/v1",
	Storage:    "https://storage.googleapis.com/storage/v1",
	Container:  "https://container.googleapis.com/v1",
	Monitoring: "https://monitoring.googleapis.com/v3",
	Billing:    "https://cloudbilling.googleapis.com/v1",
	CRM:        "https://cloudresourcemanager.googleapis.com/v3",
	Userinfo:   "https://openidconnect.googleapis.com/v1/userinfo",
	GKEBackup:  "https://gkebackup.googleapis.com/v1",
	Run:        "https://run.googleapis.com/v2",
}

func (e endpoints) base(a api) string {
	switch a {
	case apiCompute:
		return e.Compute
	case apiSQL:
		return e.SQL
	case apiStorage:
		return e.Storage
	case apiContainer:
		return e.Container
	case apiMonitoring:
		return e.Monitoring
	case apiBilling:
		return e.Billing
	case apiCRM:
		return e.CRM
	case apiUserinfo:
		return e.Userinfo
	case apiGKEBackup:
		return e.GKEBackup
	case apiRun:
		return e.Run
	}
	return ""
}

// call is one read request. perm is the IAM permission it needs, "" for none (the public price catalog and the
// sign-in user info). Every permission named here must be in docs/gcp-permissions.json and the other way round
// (permissions_test.go reads the perm fields of the source).
type call struct {
	api   api
	perm  string
	path  string     // path after the base URL, escaped, starting with "/" (empty for the base URL itself)
	query url.Values // nil for none
}

// readOnly refuses every request that is not a GET before it leaves the computer. It is the transport under the
// OAuth2 transport of the API client; the token exchange of the credentials uses its own client and is not affected.
type readOnly struct{ base http.RoundTripper }

// errNotRead is the error of a request readOnly refused.
var errNotRead = errors.New("gcp: CostMap only sends GET requests")

func (t readOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodGet {
		if r.Body != nil {
			_ = r.Body.Close()
		}
		return nil, fmt.Errorf("%w; a %s request was refused", errNotRead, r.Method)
	}
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(r)
}

// maxBody bounds one answer. A page of the price catalog with 5,000 SKUs is a few megabytes.
const maxBody = 64 << 20

// client sends the read requests of one check or scan.
type client struct {
	http *http.Client // its transport adds the bearer token and sits on readOnly
	ep   endpoints
	// quota is the x-goog-user-project of user credentials (empty for service accounts). When Google refuses it as a
	// quota project (USER_PROJECT_DENIED) and fallback is set, the client switches to fallback once, for all requests.
	mu        sync.Mutex
	quota     string
	fallback  string
	retryWait time.Duration
	// seen, when set, is told about every request before it is sent (tests).
	seen func(c call, u string)
}

// apiError is a non-2xx answer of a Google API, in the shape of google.rpc.Status (or the older JSON API errors of
// Cloud Storage). It never holds a token: Google does not echo it.
type apiError struct {
	API      api
	HTTP     int
	Status   string // PERMISSION_DENIED, NOT_FOUND, ...
	Reason   string // SERVICE_DISABLED, ACCESS_TOKEN_SCOPE_INSUFFICIENT, IAM_PERMISSION_DENIED, ...
	Service  string // the service of a SERVICE_DISABLED error, e.g. monitoring.googleapis.com
	Consumer string // the project of a SERVICE_DISABLED error, e.g. projects/123
	Message  string
}

func (e *apiError) Error() string {
	s := fmt.Sprintf("%s answered HTTP %d", apiNames[e.API], e.HTTP)
	if e.Status != "" {
		s += " " + e.Status
	}
	if e.Message != "" {
		s += ": " + e.Message
	}
	return s
}

// disabled reports whether the error says that an API is not enabled in the project the request is counted against.
func (e *apiError) disabled() bool {
	if e.Reason == "SERVICE_DISABLED" {
		return true
	}
	m := strings.ToLower(e.Message)
	return e.HTTP == http.StatusForbidden && (strings.Contains(m, "has not been used in project") || strings.Contains(m, "it is disabled"))
}

// asAPIError returns the apiError inside err, or nil.
func asAPIError(err error) *apiError {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae
	}
	return nil
}

// isDenied reports whether err is a refusal for lack of permission (not a disabled API).
func isDenied(err error) bool {
	ae := asAPIError(err)
	return ae != nil && !ae.disabled() && (ae.HTTP == http.StatusForbidden || ae.HTTP == http.StatusUnauthorized)
}

// isDisabled reports whether err says an API is not enabled.
func isDisabled(err error) bool {
	ae := asAPIError(err)
	return ae != nil && ae.disabled()
}

// isNotFound reports whether err is a 404.
func isNotFound(err error) bool {
	ae := asAPIError(err)
	return ae != nil && ae.HTTP == http.StatusNotFound
}

// errorBody is the JSON of an error answer.
type errorBody struct {
	Error struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
		Details []struct {
			Type     string            `json:"@type"`
			Reason   string            `json:"reason"`
			Metadata map[string]string `json:"metadata"`
		} `json:"details"`
		Errors []struct {
			Reason string `json:"reason"`
		} `json:"errors"`
	} `json:"error"`
}

func parseError(a api, status int, body []byte) *apiError {
	e := &apiError{API: a, HTTP: status}
	var b errorBody
	if json.Unmarshal(body, &b) == nil {
		e.Status, e.Message = b.Error.Status, b.Error.Message
		for _, d := range b.Error.Details {
			if d.Reason != "" && e.Reason == "" {
				e.Reason = d.Reason
			}
			if d.Metadata != nil {
				if v := d.Metadata["service"]; v != "" && e.Service == "" {
					e.Service = v
				}
				if v := d.Metadata["consumer"]; v != "" && e.Consumer == "" {
					e.Consumer = v
				}
			}
		}
		if e.Reason == "" && len(b.Error.Errors) > 0 {
			e.Reason = b.Error.Errors[0].Reason
		}
	}
	e.Message = shorten(oneLine(e.Message), 300)
	if e.Message == "" {
		e.Message = http.StatusText(status)
	}
	return e
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func shorten(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// get sends one GET and decodes the JSON answer into out. It tries again on 429 and 5xx answers.
func (c *client) get(ctx context.Context, cl call, out any) error {
	u := c.ep.base(cl.api) + cl.path
	if len(cl.query) > 0 {
		u += "?" + cl.query.Encode()
	}
	if c.seen != nil {
		c.seen(cl, u)
	}
	var last error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			wait := c.retryWait << (attempt - 1)
			t := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				t.Stop()
				return ctx.Err()
			case <-t.C:
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return fmt.Errorf("%s: %w", apiNames[cl.api], err)
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "costmap")
		if q := c.quotaNow(); q != "" && cl.api != apiUserinfo {
			req.Header.Set("X-Goog-User-Project", q)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, errNotRead) {
				return err
			}
			last = fmt.Errorf("%s: %w", apiNames[cl.api], cleanURLError(err))
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
		resp.Body.Close()
		if err != nil {
			last = fmt.Errorf("%s: reading the answer: %w", apiNames[cl.api], err)
			continue
		}
		if len(body) > maxBody {
			return fmt.Errorf("%s: the answer is larger than %d MB", apiNames[cl.api], maxBody>>20)
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			last = parseError(cl.api, resp.StatusCode, body)
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			perr := parseError(cl.api, resp.StatusCode, body)
			if ae := asAPIError(perr); ae != nil && ae.Reason == "USER_PROJECT_DENIED" && c.useFallback() {
				attempt-- // the same request again, with the other quota project; not a retry of a failure
				continue
			}
			return perr
		}
		if out == nil {
			return nil
		}
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("%s: the answer is not the JSON CostMap expects: %w", apiNames[cl.api], err)
		}
		return nil
	}
	return last
}

// cleanURLError drops the URL from a transport error: it holds the project id and query, which add nothing.
func cleanURLError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// pages calls get with pageToken until the answer has no nextPageToken. next decodes one page and returns its
// token. At most maxPages pages are read.
func (c *client) pages(ctx context.Context, cl call, next func(raw json.RawMessage) (string, error)) error {
	const maxPages = 500
	q := url.Values{}
	for k, v := range cl.query {
		q[k] = v
	}
	for i := 0; i < maxPages; i++ {
		cl.query = q
		var raw json.RawMessage
		if err := c.get(ctx, cl, &raw); err != nil {
			return err
		}
		tok, err := next(raw)
		if err != nil {
			return fmt.Errorf("%s: %w", apiNames[cl.api], err)
		}
		if tok == "" {
			return nil
		}
		q = url.Values{}
		for k, v := range cl.query {
			q[k] = v
		}
		q.Set("pageToken", tok)
	}
	return fmt.Errorf("%s: more than %d pages", apiNames[cl.api], maxPages)
}

// i64 is an int64 that Google's JSON writes as a string ("10") or, in some APIs, as a number.
type i64 int64

func (v *i64) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*v = 0
		return nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		f, ferr := strconv.ParseFloat(s, 64)
		if ferr != nil {
			return fmt.Errorf("not a number: %q", s)
		}
		n = int64(f)
	}
	*v = i64(n)
	return nil
}

// lastPart returns what follows the last "/" of a URL or resource name.
func lastPart(s string) string {
	if i := strings.LastIndexByte(s, '/'); i >= 0 {
		return s[i+1:]
	}
	return s
}

// regionOfZone returns the region of a zone name: "europe-west1-b" -> "europe-west1".
func regionOfZone(zone string) string {
	if i := strings.LastIndexByte(zone, '-'); i > 0 {
		return zone[:i]
	}
	return zone
}

// resourceName turns a Compute Engine self link ("https://www.googleapis.com/compute/v1/projects/p/zones/z/disks/d")
// into the full resource name "//compute.googleapis.com/projects/p/zones/z/disks/d", the id CostMap uses.
func resourceName(selfLink string) string {
	i := strings.Index(selfLink, "/projects/")
	if i < 0 {
		return selfLink
	}
	return "//compute.googleapis.com" + selfLink[i:]
}

func parseTime(s string) *time.Time {
	if s == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return nil
	}
	t = t.UTC()
	return &t
}

// quotaNow is the quota project requests carry now.
func (c *client) quotaNow() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.quota
}

// useFallback switches to the fallback quota project, once. It reports whether it switched.
func (c *client) useFallback() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fallback == "" || c.quota == c.fallback {
		return false
	}
	c.quota, c.fallback = c.fallback, ""
	return true
}
