package price

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"sync/atomic"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/pricing"
	"github.com/aws/aws-sdk-go-v2/service/pricing/types"
)

const (
	// maxConcurrent is the number of GetProducts requests in flight at once. The quota is a bucket of 10 refilled
	// at 5 per second (notes section 2.1); four workers stay under it for answers that take about 0.75 s each.
	maxConcurrent = 4
	// throttleAttempts is how often one page is asked for when the API keeps answering with a throttling error.
	throttleAttempts = 6
	backoffBase      = 500 * time.Millisecond
	backoffMax       = 8 * time.Second
	// maxPages stops a query that is far too wide (100 products per page). Verified queries return 1 to 3 products.
	maxPages = 50
)

// productsAPI is the part of the AWS SDK pricing client this package uses. Tests replace it with a fake.
type productsAPI interface {
	GetProducts(ctx context.Context, in *pricing.GetProductsInput, optFns ...func(*pricing.Options)) (*pricing.GetProductsOutput, error)
}

// endpoint is one of the regional Price List Query API endpoints.
type endpoint struct {
	region string
	api    productsAPI
}

type fetcher struct {
	endpoints []endpoint
	preferred atomic.Int32 // index of the endpoint that answered last
	sem       chan struct{}
	sleep     func(ctx context.Context, d time.Duration) error
	jitter    func() float64 // in [0,1)
}

func newFetcher(endpoints []endpoint) *fetcher {
	return &fetcher{
		endpoints: endpoints,
		sem:       make(chan struct{}, maxConcurrent),
		sleep:     sleepCtx,
		jitter:    rand.Float64,
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// products returns every PriceList string that matches the filters, following pagination. It tries the preferred
// endpoint first and the others when that one cannot be reached or fails on its side.
func (f *fetcher) products(ctx context.Context, service string, filters []filter) ([]string, error) {
	if len(f.endpoints) == 0 {
		return nil, errors.New("no AWS pricing endpoint configured")
	}
	first := int(f.preferred.Load())
	var firstErr error
	for n := 0; n < len(f.endpoints); n++ {
		i := (first + n) % len(f.endpoints)
		list, err := f.all(ctx, f.endpoints[i].api, service, filters)
		if err == nil {
			f.preferred.Store(int32(i))
			return list, nil
		}
		err = &apiError{region: f.endpoints[i].region, service: service, err: err}
		if firstErr == nil {
			firstErr = err
		}
		if ctx.Err() != nil || !worthFallback(err) {
			break
		}
	}
	return nil, firstErr
}

// all reads all pages of one query from one endpoint.
func (f *fetcher) all(ctx context.Context, api productsAPI, service string, filters []filter) ([]string, error) {
	in := &pricing.GetProductsInput{
		ServiceCode:   awssdk.String(service),
		FormatVersion: awssdk.String("aws_v1"),
		MaxResults:    awssdk.Int32(100),
	}
	for _, x := range filters {
		in.Filters = append(in.Filters, types.Filter{
			// Plain strings: the notes could not confirm that this SDK version has a constant for CONTAINS.
			Type:  types.FilterType(x.Type),
			Field: awssdk.String(x.Field),
			Value: awssdk.String(x.Value),
		})
	}
	var list []string
	for page := 1; ; page++ {
		if page > maxPages {
			return nil, localError(fmt.Sprintf("more than %d pages of products; the filters are too wide", maxPages))
		}
		out, err := f.page(ctx, api, in)
		if err != nil {
			return nil, err
		}
		if out == nil {
			return nil, localError("empty answer")
		}
		list = append(list, out.PriceList...)
		next := awssdk.ToString(out.NextToken)
		if next == "" {
			return list, nil
		}
		if next == awssdk.ToString(in.NextToken) {
			return nil, localError("the API repeated a page token")
		}
		in.NextToken = awssdk.String(next)
	}
}

// page asks for one page, at most maxConcurrent at a time, and retries throttling errors with exponential backoff
// and jitter.
func (f *fetcher) page(ctx context.Context, api productsAPI, in *pricing.GetProductsInput) (*pricing.GetProductsOutput, error) {
	for attempt := 1; ; attempt++ {
		out, err := f.once(ctx, api, in)
		if err == nil {
			return out, nil
		}
		if !isThrottle(err) || attempt >= throttleAttempts || ctx.Err() != nil {
			return nil, err
		}
		d := backoffBase << (attempt - 1)
		if d > backoffMax {
			d = backoffMax
		}
		// "Equal jitter": between half and the whole of the step, so retries of parallel workers spread out.
		d = d/2 + time.Duration(f.jitter()*float64(d/2))
		if err := f.sleep(ctx, d); err != nil {
			return nil, err
		}
	}
}

func (f *fetcher) once(ctx context.Context, api productsAPI, in *pricing.GetProductsInput) (*pricing.GetProductsOutput, error) {
	select {
	case f.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-f.sem }()
	return api.GetProducts(ctx, in)
}

// coded is implemented by AWS API errors (smithy.APIError).
type coded interface {
	ErrorCode() string
}

func errorCode(err error) string {
	var c coded
	if errors.As(err, &c) {
		return c.ErrorCode()
	}
	return ""
}

func isThrottle(err error) bool {
	switch errorCode(err) {
	case "ThrottlingException", "Throttling", "ThrottledException", "TooManyRequestsException",
		"RequestLimitExceeded", "RequestThrottled", "RequestThrottledException":
		return true
	}
	return false
}

// worthFallback reports whether another endpoint could answer where this one failed. A request that the service
// understood and refused (no permission, bad parameter) gets the same answer everywhere.
func worthFallback(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	switch errorCode(err) {
	case "AccessDeniedException", "InvalidParameterException", "NotFoundException", "ValidationException":
		return false
	}
	return true
}

// apiError is a failed GetProducts call. Its text names the endpoint and the AWS error code only: the message of
// an AWS error can carry the caller's ARN with the account id, and price lookup errors end up in scan results.
// The original error stays available through errors.Unwrap.
type apiError struct {
	region  string
	service string
	err     error
}

func (e *apiError) Error() string {
	what := "AWS pricing API (" + e.region + ") GetProducts for " + e.service
	switch {
	case errors.Is(e.err, context.Canceled):
		return what + " was cancelled"
	case errors.Is(e.err, context.DeadlineExceeded):
		return what + " timed out"
	}
	if code := errorCode(e.err); code != "" {
		if code == "AccessDeniedException" {
			return what + " was denied (AccessDeniedException); the credentials need pricing:GetProducts"
		}
		return what + " failed with " + code
	}
	var c coded
	if errors.As(e.err, &c) { // an API error without a code
		return what + " failed"
	}
	var local localError
	if errors.As(e.err, &local) {
		return what + " failed: " + local.Error()
	}
	return what + " failed: no answer (network or credentials problem)"
}

func (e *apiError) Unwrap() error { return e.err }

// localError is a failure found by this package itself; its text is safe to show.
type localError string

func (e localError) Error() string { return string(e) }
