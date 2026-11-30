package server

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/moveinfra/costmap/internal/awssetup"
)

// AWSSetupAPI creates the read-only access of an AWS account from the page (internal/awssetup): who the base profile
// is and the quick-create page of the stack, the state of the stack, the profile it appends to the shared config
// file, and a check through that profile. *awssetup.Setup implements it.
type AWSSetupAPI interface {
	Start(ctx context.Context, baseProfile string) (awssetup.Start, error)
	Stack(ctx context.Context, baseProfile, region string) (awssetup.StackView, error)
	WriteProfile(ctx context.Context, baseProfile, region string) (awssetup.Written, error)
	Verify(ctx context.Context, profile string) (awssetup.Verified, error)
}

const (
	setupTimeout  = 30 * time.Second
	verifyTimeout = 50 * time.Second // below the 60 s write deadline; Verify tries again while IAM spreads the role
)

// awsConfigMu keeps two writes of the shared AWS config file apart.
var awsConfigMu sync.Mutex

type awsSetupRequest struct {
	BaseProfile string `json:"base_profile"`
	Region      string `json:"region"`
	Profile     string `json:"profile"`
}

// awsSetupRoutes adds the routes of the AWS setup. They follow the rules of every route (JSON bodies, the session
// cookie, Sec-Fetch-Site); none of them is reachable without a session.
func (s *Server) awsSetupRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/aws/setup/start", s.awsSetup(func(ctx context.Context, a AWSSetupAPI, req awsSetupRequest) (any, error) {
		return a.Start(ctx, req.BaseProfile)
	}, setupTimeout))
	mux.HandleFunc("POST /api/aws/setup/stack", s.awsSetup(func(ctx context.Context, a AWSSetupAPI, req awsSetupRequest) (any, error) {
		return a.Stack(ctx, req.BaseProfile, req.Region)
	}, setupTimeout))
	mux.HandleFunc("POST /api/aws/setup/profile", s.awsSetup(func(ctx context.Context, a AWSSetupAPI, req awsSetupRequest) (any, error) {
		awsConfigMu.Lock() // one writer of the AWS config file at a time
		defer awsConfigMu.Unlock()
		return a.WriteProfile(ctx, req.BaseProfile, req.Region)
	}, setupTimeout))
	mux.HandleFunc("POST /api/aws/setup/verify", s.awsSetup(func(ctx context.Context, a AWSSetupAPI, req awsSetupRequest) (any, error) {
		return a.Verify(ctx, req.Profile)
	}, verifyTimeout))
}

func (s *Server) awsSetup(run func(context.Context, AWSSetupAPI, awsSetupRequest) (any, error), timeout time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.d.AWSSetup == nil {
			fail(w, http.StatusNotFound, "not_found", "Creating AWS access is not available here.")
			return
		}
		var req awsSetupRequest
		if !decode(w, r, &req) {
			return
		}
		for _, f := range []*string{&req.BaseProfile, &req.Region, &req.Profile} {
			if *f == "" {
				continue
			}
			v, ok := cleanText(*f, 128)
			if !ok {
				fail(w, http.StatusBadRequest, "bad_request", "A profile name or region is not valid.")
				return
			}
			*f = v
		}
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		out, err := run(ctx, s.d.AWSSetup, req)
		if err != nil {
			fail(w, http.StatusUnprocessableEntity, "failed", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, out)
	}
}
