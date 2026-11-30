package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// Get answers one GET request of the page for target, a path with its query ("/api/view?currency=EUR"), in this
// process, and returns the status and the body. No listener is involved and nothing is sent over a network.
//
// "costmap export-demo" uses it to write the answers of the demo into files for the static demo of the website: the
// answers come from the same handlers as those of "costmap demo", so the numbers are the same. The security layer
// is not involved; it guards requests that come from a browser, and this one comes from the program itself. Only
// GET can be asked for, so nothing is changed; the event stream is refused because it does not end.
func (s *Server) Get(ctx context.Context, target string) (int, []byte, error) {
	if s.d.Store == nil {
		return 0, nil, errors.New("server: no store configured")
	}
	if !strings.HasPrefix(target, "/") || strings.HasPrefix(target, "//") {
		return 0, nil, fmt.Errorf("server: %q is not a path", target)
	}
	if path, _, _ := strings.Cut(target, "?"); path == "/api/events" {
		return 0, nil, errors.New("server: the event stream cannot be read with Get")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, nil, fmt.Errorf("server: GET %s: %w", target, err)
	}
	w := &recorder{header: http.Header{}}
	s.routes.ServeHTTP(w, r)
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.status, w.body.Bytes(), nil
}

// recorder is the response writer of Get: it keeps the status and the body in memory.
type recorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (w *recorder) Header() http.Header { return w.header }

func (w *recorder) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
}

func (w *recorder) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.Write(b)
}
