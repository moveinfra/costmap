package upcloud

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
	"sync/atomic"
	"time"
)

const (
	defaultBaseURL = "https://api.upcloud.com"
	userAgent      = "costmap"
	pageSize       = 100
	maxPages       = 1000
	maxBody        = 64 << 20
	requestTimeout = 60 * time.Second
	maxAttempts    = 3
)

// errNotGET is returned by the transport for every request that is not a GET. UpCloud tokens cannot be limited to
// read-only access, so the client itself refuses to send anything that could change the account.
var errNotGET = errors.New("upcloud: only GET requests are allowed")

// errRedirect is returned instead of following a redirect, so that the token never travels to another address.
var errRedirect = errors.New("upcloud: redirect refused")

// getOnly is a transport that passes GET requests on and refuses everything else.
type getOnly struct{ next http.RoundTripper }

// RoundTrip implements http.RoundTripper.
func (t getOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodGet {
		return nil, errNotGET
	}
	return t.next.RoundTrip(r)
}

// newHTTPClient returns an HTTP client that can only send GET requests and never follows redirects.
func newHTTPClient(next http.RoundTripper) *http.Client {
	if next == nil {
		next = http.DefaultTransport
	}
	return &http.Client{
		Transport:     getOnly{next: next},
		Timeout:       requestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return errRedirect },
	}
}

// apiError is a non-2xx answer of the API. It never holds the response body, only the short code and message.
type apiError struct {
	Path    string
	Status  int
	Code    string
	Message string
}

// Error implements error.
func (e *apiError) Error() string {
	s := fmt.Sprintf("GET %s: HTTP %d", e.Path, e.Status)
	switch {
	case e.Code != "" && e.Message != "":
		s += " (" + e.Code + ": " + e.Message + ")"
	case e.Code != "":
		s += " (" + e.Code + ")"
	case e.Message != "":
		s += " (" + e.Message + ")"
	}
	return s
}

// statusOf returns the HTTP status of an API error, or 0 for any other error.
func statusOf(err error) int {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.Status
	}
	return 0
}

// client talks to the UpCloud API for the duration of one Check or Scan. It holds the token, so it must never be
// logged, printed or stored.
type client struct {
	base      string
	token     string
	http      *http.Client
	retryWait time.Duration
	succeeded atomic.Int64
}

// get sends one GET request and decodes the JSON answer into out. path starts with "/1.3/". Answers 429, 502, 503 and
// 504 are retried a few times.
func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	var err error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			wait := c.retryWait << (attempt - 1)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
		}
		var retry bool
		retry, err = c.getOnce(ctx, path, query, out)
		if err == nil {
			c.succeeded.Add(1)
			return nil
		}
		if !retry {
			return err
		}
	}
	return err
}

func (c *client) getOnce(ctx context.Context, path string, query url.Values, out any) (retry bool, err error) {
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return false, fmt.Errorf("GET %s: invalid request", path)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, fmt.Errorf("GET %s: %w", path, stripURL(err))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, fmt.Errorf("GET %s: reading the answer failed: %w", path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		ae := &apiError{Path: path, Status: resp.StatusCode}
		ae.Code, ae.Message = parseErrorBody(body)
		switch resp.StatusCode {
		case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true, ae
		}
		return false, ae
	}
	if len(body) > maxBody {
		return false, fmt.Errorf("GET %s: the answer is larger than %d MB", path, maxBody>>20)
	}
	if out == nil {
		return false, nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return false, fmt.Errorf("GET %s: unexpected answer: %w", path, err)
	}
	return false, nil
}

// stripURL removes the request URL from a transport error; the path is added by the caller.
func stripURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// parseErrorBody reads the two error shapes of the API: the legacy {"error":{"error_code","error_message"}} and the
// RFC 7807 problem document of the managed services. Anything else gives empty strings.
func parseErrorBody(body []byte) (code, message string) {
	var e struct {
		Error struct {
			Code    string `json:"error_code"`
			Message string `json:"error_message"`
		} `json:"error"`
		Type          string `json:"type"`
		Title         string `json:"title"`
		InvalidParams []struct {
			Name   string `json:"name"`
			Reason string `json:"reason"`
		} `json:"invalid_params"`
	}
	if json.Unmarshal(body, &e) != nil {
		return "", ""
	}
	if e.Error.Code != "" || e.Error.Message != "" {
		return clip(e.Error.Code, 60), clip(e.Error.Message, 200)
	}
	if i := strings.LastIndexByte(e.Type, '#'); i >= 0 {
		code = e.Type[i+1:]
	}
	message = e.Title
	if len(e.InvalidParams) > 0 && e.InvalidParams[0].Reason != "" {
		message = e.InvalidParams[0].Reason
	}
	return clip(code, 60), clip(message, 200)
}

// clip shortens s to at most n bytes without cutting a UTF-8 sequence, and replaces control characters.
func clip(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut] + "..."
}

// paged reads a list page by page with limit=100 and a growing offset. fetch returns one page. key returns the
// identity of an item; items seen before are dropped, and a page without any new item ends the loop, so an endpoint
// that ignores offset cannot cause an endless loop or duplicates. On an error the items read so far are returned
// together with the error.
func paged[T any](fetch func(q url.Values) ([]T, error), key func(T) string) ([]T, error) {
	var all []T
	seen := map[string]bool{}
	for page := 0; page < maxPages; page++ {
		q := url.Values{}
		q.Set("limit", strconv.Itoa(pageSize))
		q.Set("offset", strconv.Itoa(page*pageSize))
		items, err := fetch(q)
		if err != nil {
			return all, err
		}
		added := 0
		for _, it := range items {
			k := key(it)
			if k != "" {
				if seen[k] {
					continue
				}
				seen[k] = true
			}
			all = append(all, it)
			added++
		}
		if len(items) < pageSize || added == 0 {
			return all, nil
		}
	}
	return all, fmt.Errorf("list has more than %d pages; the rest was not read", maxPages)
}

// pagedArray reads a managed-service list (a bare JSON array) page by page.
func pagedArray[T any](ctx context.Context, c *client, path string, key func(T) string) ([]T, error) {
	return paged(func(q url.Values) ([]T, error) {
		var items []T
		err := c.get(ctx, path, q, &items)
		return items, err
	}, key)
}
