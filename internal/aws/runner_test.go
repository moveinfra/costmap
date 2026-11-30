package aws

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
)

type eventLog struct {
	mu     sync.Mutex
	events []provider.Event
}

func (l *eventLog) add(ev provider.Event) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, ev)
}

// statuses returns the statuses seen for a scope, in order.
func (l *eventLog) statuses(scope string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, ev := range l.events {
		if ev.Scope == scope {
			out = append(out, ev.Status)
		}
	}
	return out
}

func (l *eventLog) last(scope string) provider.Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out provider.Event
	for _, ev := range l.events {
		if ev.Scope == scope {
			out = ev
		}
	}
	return out
}

func testRunner(log *eventLog) *runner {
	return &runner{
		maxRegions:   maxParallelRegions,
		maxPerRegion: maxParallelCollectors,
		timeout:      time.Minute,
		env:          func(region string) collect.Env { return collect.Env{Region: region} },
		emit:         log.add,
		classify:     testClassifier(true, false).classify,
	}
}

// testClassifier returns a classifier with fixed answers: whether AWS host names resolve in general, and whether
// the failing host resolves when asked again.
func testClassifier(reachable, resolves bool) *classifier {
	return newClassifier(func(context.Context, string) bool { return reachable },
		func(context.Context, string) bool { return resolves })
}

func apiError(code, message string) error {
	return &smithy.OperationError{ServiceID: "EC2", OperationName: "DescribeThings",
		Err: &smithy.GenericAPIError{Code: code, Message: message}}
}

// httpAPIError is apiError as it arrives from the SDK: with the HTTP status of the answer.
func httpAPIError(status int, code, message string) error {
	return &smithy.OperationError{ServiceID: "EC2", OperationName: "DescribeThings",
		Err: &awshttp.ResponseError{
			ResponseError: &smithyhttp.ResponseError{
				Response: &smithyhttp.Response{Response: &http.Response{StatusCode: status}},
				Err:      &smithy.GenericAPIError{Code: code, Message: message},
			},
			RequestID: "0123",
		}}
}

func resourcesNamed(e *collect.Env, name string, n int) []model.Resource {
	out := make([]model.Resource, n)
	for i := range out {
		out[i] = model.Resource{ID: fmt.Sprintf("arn:aws:%s:%s:123456789012:thing/%d", name, e.Region, i)}
	}
	return out
}

func TestRunnerOrderIsStable(t *testing.T) {
	names := []string{"alpha", "beta", "gamma", "delta", "epsilon"}
	regions := []string{"global", "eu-central-1", "eu-west-1", "us-east-1"}
	var groups []group
	for ri, region := range regions {
		g := group{region: region}
		for ti, name := range names {
			delay := time.Duration((len(regions)-ri)*(len(names)-ti)) * time.Millisecond
			g.tasks = append(g.tasks, task{name: name, run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
				time.Sleep(delay) // later tasks finish first
				return resourcesNamed(e, name, 2), nil
			}})
		}
		groups = append(groups, g)
	}
	var want []string
	for _, region := range regions {
		for _, name := range names {
			for i := 0; i < 2; i++ {
				want = append(want, fmt.Sprintf("arn:aws:%s:%s:123456789012:thing/%d", name, region, i))
			}
		}
	}
	for round := 0; round < 3; round++ {
		log := &eventLog{}
		resources, gaps := testRunner(log).run(context.Background(), groups)
		if len(gaps) != 0 {
			t.Fatalf("unexpected gaps %v", gaps)
		}
		var got []string
		for _, r := range resources {
			got = append(got, r.ID)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("round %d: order differs\n got %v\nwant %v", round, got, want)
		}
		if s := log.statuses("eu-west-1 / gamma"); !reflect.DeepEqual(s, []string{"scanning", "done"}) {
			t.Fatalf("events for one step = %v", s)
		}
		if ev := log.last("eu-west-1 / gamma"); ev.Count != 2 {
			t.Fatalf("done event count = %d, want 2", ev.Count)
		}
	}
}

func TestRunnerParallelLimits(t *testing.T) {
	const regions, tasks = 15, 9
	var (
		mu          sync.Mutex
		running     = map[string]int{}
		maxInRegion int
		maxRegions  int
		ran         atomic.Int32
	)
	var groups []group
	for r := 0; r < regions; r++ {
		g := group{region: fmt.Sprintf("region-%02d", r)}
		for i := 0; i < tasks; i++ {
			g.tasks = append(g.tasks, task{name: fmt.Sprintf("c%d", i), run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
				mu.Lock()
				running[e.Region]++
				if running[e.Region] > maxInRegion {
					maxInRegion = running[e.Region]
				}
				if len(running) > maxRegions {
					maxRegions = len(running)
				}
				mu.Unlock()
				time.Sleep(3 * time.Millisecond)
				mu.Lock()
				running[e.Region]--
				if running[e.Region] == 0 {
					delete(running, e.Region)
				}
				mu.Unlock()
				ran.Add(1)
				return nil, nil
			}})
		}
		groups = append(groups, g)
	}
	testRunner(&eventLog{}).run(context.Background(), groups)
	if ran.Load() != regions*tasks {
		t.Fatalf("ran %d tasks, want %d", ran.Load(), regions*tasks)
	}
	if maxInRegion > maxParallelCollectors || maxInRegion < 2 {
		t.Fatalf("at most %d collectors ran in one region at once; the limit is %d and they must run in parallel", maxInRegion, maxParallelCollectors)
	}
	if maxRegions > maxParallelRegions || maxRegions < 2 {
		t.Fatalf("at most %d regions ran at once; the limit is %d and they must run in parallel", maxRegions, maxParallelRegions)
	}
	if maxParallelRegions != 6 || maxParallelCollectors != 4 {
		t.Fatalf("limits are %d regions and %d collectors, want 6 and 4", maxParallelRegions, maxParallelCollectors)
	}
}

func TestRunnerTurnsFailuresIntoGaps(t *testing.T) {
	fail := func(err error) func(context.Context, *collect.Env) ([]model.Resource, error) {
		return func(context.Context, *collect.Env) ([]model.Resource, error) { return nil, err }
	}
	groups := []group{{region: "eu-central-1", tasks: []task{
		{name: "denied", run: fail(apiError("UnauthorizedOperation", "You are not authorized to perform this operation. User: arn:aws:iam::123456789012:user/example is not authorized to perform: ec2:DescribeThings because no identity-based policy allows it"))},
		{name: "ok", run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
			e.Gap(model.Gap{Status: model.GapSkipped, Message: "Metric budget used up."})
			e.Gap(model.Gap{Scope: "eu-central-1 / ok / detail", Message: "One page missing."})
			return resourcesNamed(e, "ok", 1), nil
		}},
		{name: "optin", run: fail(apiError("OptInRequired", "You are not subscribed to this service."))},
		{name: "broken", run: fail(apiError("InternalFailure", "something   broke\n badly"))},
		{name: "panics", run: func(context.Context, *collect.Env) ([]model.Resource, error) {
			var m map[string]int
			m["x"] = 1
			return nil, nil
		}},
		{name: "partial", run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
			return resourcesNamed(e, "partial", 2), apiError("ThrottlingException", "Rate exceeded")
		}},
	}}}
	log := &eventLog{}
	resources, gaps := testRunner(log).run(context.Background(), groups)

	want := []model.Gap{
		{Scope: "eu-central-1 / denied", Status: model.GapDenied, Message: "The credentials may not call ec2:DescribeThings."},
		{Scope: "eu-central-1 / ok", Status: model.GapSkipped, Message: "Metric budget used up."},
		{Scope: "eu-central-1 / ok / detail", Status: model.GapPartial, Message: "One page missing."},
		{Scope: "eu-central-1 / optin", Status: model.GapUnavailable, Message: "The service is not available for this account in this region (OptInRequired)."},
		{Scope: "eu-central-1 / broken", Status: model.GapError, Message: "Failed in EC2 DescribeThings: InternalFailure: something broke badly"},
	}
	if len(gaps) != 7 {
		t.Fatalf("got %d gaps, want 7: %+v", len(gaps), gaps)
	}
	for i, w := range want {
		if gaps[i] != w {
			t.Errorf("gap %d = %+v\n        want %+v", i, gaps[i], w)
		}
	}
	if gaps[5].Scope != "eu-central-1 / panics" || gaps[5].Status != model.GapError {
		t.Errorf("a panic must become an error gap, got %+v", gaps[5])
	}
	if gaps[6].Scope != "eu-central-1 / partial" || gaps[6].Status != model.GapError {
		t.Errorf("throttling after all retries must be an error gap, got %+v", gaps[6])
	}
	if len(resources) != 3 {
		t.Errorf("got %d resources, want 3 (one from ok, two returned next to an error)", len(resources))
	}
	for scope, status := range map[string]string{
		"eu-central-1 / denied": "denied", "eu-central-1 / ok": "done", "eu-central-1 / optin": "skipped",
		"eu-central-1 / broken": "failed", "eu-central-1 / panics": "failed", "eu-central-1 / partial": "failed",
	} {
		if s := log.statuses(scope); len(s) != 2 || s[0] != "scanning" || s[1] != status {
			t.Errorf("events for %s = %v, want [scanning %s]", scope, s, status)
		}
	}
}

func TestRunnerSoftFailureIsNotAGap(t *testing.T) {
	var got []string
	groups := []group{{region: "eu-west-1", tasks: []task{{
		name: "soft",
		run: func(context.Context, *collect.Env) ([]model.Resource, error) {
			return nil, apiError("AccessDenied", "no")
		},
		fail: func(region string, status model.GapStatus, message string) {
			got = append(got, region+"|"+string(status))
		},
	}}}}
	log := &eventLog{}
	_, gaps := testRunner(log).run(context.Background(), groups)
	if len(gaps) != 0 {
		t.Fatalf("unexpected gaps %v", gaps)
	}
	if !reflect.DeepEqual(got, []string{"eu-west-1|denied"}) {
		t.Fatalf("fail callback got %v", got)
	}
	if log.last("eu-west-1 / soft").Status != "denied" {
		t.Fatalf("event status = %q", log.last("eu-west-1 / soft").Status)
	}
}

func TestRunnerTimeout(t *testing.T) {
	r := testRunner(&eventLog{})
	r.timeout = 20 * time.Millisecond
	groups := []group{{region: "eu-west-1", tasks: []task{{name: "slow", run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
		<-ctx.Done()
		return nil, fmt.Errorf("list things: %w", ctx.Err())
	}}}}}
	_, gaps := r.run(context.Background(), groups)
	if len(gaps) != 1 || gaps[0].Status != model.GapError || gaps[0].Message != "Timed out; the resources here are not listed." {
		t.Fatalf("gaps = %+v", gaps)
	}
}

func TestRunnerCancellationStopsPromptly(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var started atomic.Int32
	release := make(chan struct{})
	defer close(release)

	var groups []group
	for r := 0; r < 20; r++ {
		g := group{region: fmt.Sprintf("region-%02d", r)}
		for i := 0; i < 10; i++ {
			g.tasks = append(g.tasks, task{name: fmt.Sprintf("c%d", i), run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
				if started.Add(1) == 3 {
					cancel()
				}
				if e.Region == "region-00" && e.Gap != nil {
					<-release // a collector that ignores cancellation must not hold the scan
					return nil, nil
				}
				<-ctx.Done()
				return nil, ctx.Err()
			}})
		}
		groups = append(groups, g)
	}
	begin := time.Now()
	done := make(chan struct{})
	var gaps []model.Gap
	go func() {
		_, gaps = testRunner(&eventLog{}).run(ctx, groups)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the runner did not return after cancellation")
	}
	if time.Since(begin) > 2*time.Second {
		t.Fatalf("cancellation took %s", time.Since(begin))
	}
	if n := started.Load(); n > maxParallelRegions*maxParallelCollectors {
		t.Fatalf("%d tasks started; no new task may start after cancellation", n)
	}
	for _, g := range gaps {
		if g.Status == model.GapDenied || g.Status == model.GapUnavailable {
			t.Fatalf("cancellation must not be classified as %s", g.Status)
		}
	}
}

func TestClassify(t *testing.T) {
	online := testClassifier(true, false)
	offline := testClassifier(false, false)
	flaky := testClassifier(true, true)
	tests := []struct {
		name string
		c    *classifier
		err  error
		want model.GapStatus
	}{
		{"ec2 denied", online, apiError("UnauthorizedOperation", "no"), model.GapDenied},
		{"access denied", online, apiError("AccessDenied", "no"), model.GapDenied},
		{"access denied exception", online, apiError("AccessDeniedException", "no"), model.GapDenied},
		{"sns authorization error", online, apiError("AuthorizationError", "no"), model.GapDenied},
		{"kms style code", online, apiError("KMSAccessDeniedException", "no"), model.GapDenied},
		{"region auth failure", online, apiError("AuthFailure", "AWS was not able to validate the provided access credentials"), model.GapDenied},
		{"region unrecognized client", online, apiError("UnrecognizedClientException", "The security token included in the request is invalid."), model.GapDenied},
		{"region invalid token", online, apiError("InvalidClientTokenId", "x"), model.GapDenied},
		{"opt in required", online, apiError("OptInRequired", "x"), model.GapUnavailable},
		{"subscription required", online, apiError("SubscriptionRequiredException", "x"), model.GapUnavailable},
		{"region setup", online, apiError("RegionSetupInProgressException", "x"), model.GapUnavailable},
		{"throttled", online, apiError("RequestLimitExceeded", "x"), model.GapError},
		{"server error", online, apiError("InternalError", "x"), model.GapError},
		{"validation", online, apiError("InvalidParameterCombination", "You have requested up to 10080 datapoints"), model.GapError},
		{"expired token 400", online, httpAPIError(400, "ExpiredToken", "The security token included in the request is expired"), model.GapError},
		{"expired token 403", online, httpAPIError(403, "ExpiredToken", "The security token included in the request is expired"), model.GapError},
		{"expired token exception 400", online, httpAPIError(400, "ExpiredTokenException", "x"), model.GapError},
		{"expired token exception 403", online, httpAPIError(403, "ExpiredTokenException", "x"), model.GapError},
		{"request expired 400", online, httpAPIError(400, "RequestExpired", "Request has expired."), model.GapError},
		{"request expired 403", online, httpAPIError(403, "RequestExpired", "Request has expired."), model.GapError},
		{"signature mismatch 400", online, httpAPIError(400, "SignatureDoesNotMatch", "x"), model.GapError},
		{"signature mismatch 403", online, httpAPIError(403, "SignatureDoesNotMatch", "x"), model.GapError},
		{"invalid signature 400", online, httpAPIError(400, "InvalidSignatureException", "x"), model.GapError},
		{"invalid signature 403", online, httpAPIError(403, "InvalidSignatureException", "x"), model.GapError},
		{"clock skew 400", online, httpAPIError(400, "RequestTimeTooSkewed", "x"), model.GapError},
		{"clock skew 403", online, httpAPIError(403, "RequestTimeTooSkewed", "x"), model.GapError},
		{"invalid access key 400", online, httpAPIError(400, "InvalidAccessKeyId", "x"), model.GapError},
		{"invalid access key 403", online, httpAPIError(403, "InvalidAccessKeyId", "x"), model.GapError},
		{"unknown code with 403 is still denied", online, httpAPIError(403, "SomethingForbidding", "x"), model.GapDenied},
		{"region invalid token 403 stays a region refusal", online, httpAPIError(403, "InvalidClientTokenId", "x"), model.GapDenied},
		{"endpoint resolution", online, fmt.Errorf("operation error X: Y, failed to resolve service endpoint, no endpoint"), model.GapUnavailable},
		{"no such host, network fine", online, fmt.Errorf("operation error: %w", &netDNSNotFound), model.GapUnavailable},
		{"no such host, but the name resolves on a second try", flaky, fmt.Errorf("operation error: %w", &netDNSNotFound), model.GapError},
		{"no such host, network down", offline, fmt.Errorf("operation error: %w", &netDNSNotFound), model.GapError},
		{"timeout", online, fmt.Errorf("x: %w", context.DeadlineExceeded), model.GapError},
		{"cancelled", online, context.Canceled, model.GapError},
		{"plain error", online, errors.New("unexpected end of JSON input"), model.GapError},
		{"nil", online, nil, model.GapError},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			status, message := tc.c.classify(context.Background(), "eu-central-1", tc.err)
			if status != tc.want {
				t.Fatalf("status = %s, want %s (message %q)", status, tc.want, message)
			}
			if message == "" || len(message) > 300 {
				t.Fatalf("message must be short and not empty: %q", message)
			}
		})
	}
}

// TestClassifyCredentialErrors checks the wording: an expired session or a wrong clock must not send the reader to the
// IAM policy, and a 400 and a 403 answer must read the same.
func TestClassifyCredentialErrors(t *testing.T) {
	c := testClassifier(true, false)
	const clock = " Check the clock of this computer."
	for code, hint := range map[string]string{
		"ExpiredToken": "", "ExpiredTokenException": "", "InvalidAccessKeyId": "",
		"RequestExpired": clock, "SignatureDoesNotMatch": clock, "InvalidSignatureException": clock, "RequestTimeTooSkewed": clock,
	} {
		want := "The credentials expired or were rejected (" + code + ") in EC2 DescribeThings; sign in again and scan again." + hint
		for _, httpCode := range []int{400, 403} {
			status, message := c.classify(context.Background(), "eu-central-1", httpAPIError(httpCode, code, "secret detail"))
			if status != model.GapError || message != want {
				t.Errorf("%s with HTTP %d: %s %q, want error %q", code, httpCode, status, message, want)
			}
			if eventStatus(status) != "failed" {
				t.Errorf("%s: progress status %q, want failed", code, eventStatus(status))
			}
		}
		// Without an operation around it the sentence still reads.
		_, message := c.classify(context.Background(), "eu-central-1", &smithy.GenericAPIError{Code: code, Message: "x"})
		if message != "The credentials expired or were rejected ("+code+"); sign in again and scan again."+hint {
			t.Errorf("%s without operation: %q", code, message)
		}
	}
	if len(credentialCodes) != 7 {
		t.Errorf("credentialCodes has %d entries; extend this test with the new ones", len(credentialCodes))
	}
	for code := range credentialCodes {
		if regionAuthCodes[code] || isDeniedCode(code) {
			t.Errorf("%s is in two code lists", code)
		}
	}
	for code := range clockCodes {
		if !credentialCodes[code] {
			t.Errorf("clock code %s is not a credential code", code)
		}
	}
}

func TestClassifyMessagesStayShortAndClean(t *testing.T) {
	c := newClassifier(nil, nil)
	long := make([]byte, 5000)
	for i := range long {
		long[i] = 'x'
	}
	_, message := c.classify(context.Background(), "eu-central-1", apiError("InternalFailure", string(long)))
	if len(message) > 260 {
		t.Fatalf("message has %d bytes", len(message))
	}
	_, message = c.classify(context.Background(), "eu-central-1",
		apiError("AccessDenied", "User: arn:aws:iam::123456789012:user/example is not authorized to perform: s3:ListAllMyBuckets"))
	if message != "The credentials may not call s3:ListAllMyBuckets." {
		t.Fatalf("message = %q", message)
	}
	// A nil probe means the network cannot be vouched for, so a missing host is an error, not "unavailable".
	status, _ := c.classify(context.Background(), "eu-central-1", &netDNSNotFound)
	if status != model.GapError {
		t.Fatalf("status = %s, want error", status)
	}
}

func TestClassifierProbesOncePerRegion(t *testing.T) {
	var calls atomic.Int32
	c := newClassifier(func(context.Context, string) bool { calls.Add(1); return true }, nil)
	for i := 0; i < 5; i++ {
		c.classify(context.Background(), "eu-central-1", &netDNSNotFound)
	}
	c.classify(context.Background(), "eu-west-1", &netDNSNotFound)
	if calls.Load() != 2 {
		t.Fatalf("probe ran %d times, want 2", calls.Load())
	}
}

func TestRunnerRetriesTransientDNSFailures(t *testing.T) {
	var attempts, steady atomic.Int32
	groups := []group{{region: "eu-west-1", tasks: []task{
		{name: "flaky", run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
			e.Gap(model.Gap{Status: model.GapSkipped, Message: "Recorded once per attempt."})
			if attempts.Add(1) < 3 {
				return nil, fmt.Errorf("operation error: %w", &netDNSNotFound)
			}
			return resourcesNamed(e, "flaky", 1), nil
		}},
		{name: "always", run: func(context.Context, *collect.Env) ([]model.Resource, error) {
			steady.Add(1)
			return nil, fmt.Errorf("operation error: %w", &netDNSNotFound)
		}},
		{name: "denied", run: func(context.Context, *collect.Env) ([]model.Resource, error) {
			steady.Add(100)
			return nil, apiError("AccessDenied", "no")
		}},
	}}}
	log := &eventLog{}
	r := testRunner(log)
	cls := testClassifier(true, true)
	r.classify, r.transient, r.pause = cls.classify, cls.transient, time.Millisecond
	resources, gaps := r.run(context.Background(), groups)

	if attempts.Load() != 3 || len(resources) != 1 {
		t.Fatalf("flaky collector ran %d times and gave %d resources; want 3 runs and 1 resource", attempts.Load(), len(resources))
	}
	if steady.Load() != 103 {
		t.Fatalf("a collector that keeps failing runs 1+%d times and a denied one once; counter = %d", transientRetries, steady.Load())
	}
	want := []model.Gap{
		{Scope: "eu-west-1 / flaky", Status: model.GapSkipped, Message: "Recorded once per attempt."},
		{Scope: "eu-west-1 / always", Status: model.GapError, Message: "Temporary DNS failure; the resources here are not listed. Scan again."},
		{Scope: "eu-west-1 / denied", Status: model.GapDenied, Message: "AWS refused the call (AccessDenied) in EC2 DescribeThings."},
	}
	if !reflect.DeepEqual(gaps, want) {
		t.Fatalf("gaps = %+v\nwant   %+v", gaps, want)
	}
	if s := log.statuses("eu-west-1 / flaky"); !reflect.DeepEqual(s, []string{"scanning", "done"}) {
		t.Fatalf("a retried step reports once: %v", s)
	}

	// Without a second opinion on the host name nothing is retried.
	attempts.Store(0)
	r = testRunner(log)
	r.run(context.Background(), groups[:1])
	if attempts.Load() != 1 {
		t.Fatalf("ran %d times without a transient check, want 1", attempts.Load())
	}
}
