package aws

import (
	"context"
	"errors"
	"net"
	"regexp"
	"strings"
	"sync"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/smithy-go"

	"github.com/moveinfra/costmap/internal/model"
)

// deniedCodes are API error codes that mean "the credentials may not make this call".
var deniedCodes = map[string]bool{
	"AccessDenied":                true,
	"AccessDeniedException":       true,
	"AccessDeniedFault":           true,
	"UnauthorizedOperation":       true,
	"UnauthorizedException":       true,
	"UnauthorizedAccess":          true,
	"AuthorizationError":          true,
	"AuthorizationErrorException": true,
	"NotAuthorized":               true,
	"NotAuthorizedException":      true,
	"Forbidden":                   true,
	"ForbiddenException":          true,
}

// regionAuthCodes are returned when the credentials themselves are refused in one region: the region is not enabled,
// or a session token issued by the global STS endpoint is used in an opt-in region. Observed codes: EC2 AuthFailure;
// Lambda, DynamoDB and the Tagging API UnrecognizedClientException; RDS, STS and SQS InvalidClientTokenId.
var regionAuthCodes = map[string]bool{
	"AuthFailure":                 true,
	"UnrecognizedClientException": true,
	"InvalidClientTokenId":        true,
}

// credentialCodes mean the credentials themselves, or the signature made with them, were refused everywhere: the
// session token expired, the access key is unknown, or the request was signed with a wrong clock. AWS answers most of
// them with HTTP 403, but no IAM policy change helps, so they must not read as "access denied". InvalidClientTokenId
// and UnrecognizedClientException are not here: they are regionAuthCodes.
var credentialCodes = map[string]bool{
	"ExpiredToken":              true,
	"ExpiredTokenException":     true,
	"RequestExpired":            true,
	"InvalidAccessKeyId":        true,
	"SignatureDoesNotMatch":     true,
	"InvalidSignatureException": true,
	"RequestTimeTooSkewed":      true,
}

// clockCodes are the credentialCodes that a wrong local clock produces.
var clockCodes = map[string]bool{
	"RequestExpired":            true,
	"SignatureDoesNotMatch":     true,
	"InvalidSignatureException": true,
	"RequestTimeTooSkewed":      true,
}

// unavailableCodes mean the service cannot be used in this region or account at all, so there is nothing to list.
var unavailableCodes = map[string]bool{
	"OptInRequired":                  true,
	"SubscriptionRequiredException":  true,
	"RegionSetupInProgressException": true,
}

// throttleCodes are the codes the SDK retries as throttling. Seeing one here means all retries were used up.
var throttleCodes = map[string]bool{
	"Throttling": true, "ThrottlingException": true, "ThrottledException": true, "RequestThrottledException": true,
	"TooManyRequestsException": true, "RequestLimitExceeded": true, "RequestThrottled": true, "SlowDown": true,
	"EC2ThrottledException": true, "LimitExceededException": true,
}

var deniedAction = regexp.MustCompile(`not authorized to perform:? ([A-Za-z0-9-]+:[A-Za-z0-9*]+)`)

// classifier turns a collector error into a gap status and a short message that is safe to show.
type classifier struct {
	// reachable reports whether AWS host names resolve at all for the region. A missing service endpoint and a
	// machine that lost its network both look like "no such host"; only the first may count as "unavailable".
	reachable func(ctx context.Context, region string) bool
	// resolves reports whether one host name resolves now. A lookup that failed once and works on a second try
	// was a passing resolver failure, not a missing endpoint.
	resolves func(ctx context.Context, host string) bool

	mu    sync.Mutex
	probe map[string]bool
}

func newClassifier(reachable func(ctx context.Context, region string) bool,
	resolves func(ctx context.Context, host string) bool) *classifier {
	return &classifier{reachable: reachable, resolves: resolves, probe: map[string]bool{}}
}

// transient reports whether err is a failure worth running the collector again for: a "no such host" answer for a
// name that does resolve when asked again. The SDK does not retry these, and resolvers do return them under a burst
// of parallel lookups (seen in a live scan: two regional endpoints of one service out of several hundred lookups).
func (c *classifier) transient(ctx context.Context, err error) bool {
	var dns *net.DNSError
	if !errors.As(err, &dns) || !dns.IsNotFound || dns.Name == "" || c.resolves == nil {
		return false
	}
	return c.resolves(ctx, dns.Name)
}

// classify maps err to denied, unavailable or error. The message adds to the status and does not repeat it: every
// place that shows a gap shows its status next to the message ("access denied" in the tree, the badge on the
// page), so a denied call says what was refused, not "access denied" a second time.
func (c *classifier) classify(ctx context.Context, region string, err error) (model.GapStatus, string) {
	if err == nil {
		return model.GapError, "Unknown failure."
	}
	call := operationOf(err)
	if errors.Is(err, context.DeadlineExceeded) {
		return model.GapError, "Timed out" + during(call) + "; the resources here are not listed."
	}
	if errors.Is(err, context.Canceled) {
		return model.GapError, "Cancelled" + during(call) + "."
	}

	var api smithy.APIError
	if errors.As(err, &api) {
		code := api.ErrorCode()
		switch {
		case regionAuthCodes[code]:
			return model.GapDenied, "The credentials were refused in this region (" + code + "). Either the region is not " +
				"enabled for the account, or the session token comes from the global STS endpoint, which is not valid " +
				"in opt-in regions."
		case credentialCodes[code]:
			message := "The credentials expired or were rejected (" + code + ")" + during(call) +
				"; sign in again and scan again."
			if clockCodes[code] {
				message += " Check the clock of this computer."
			}
			return model.GapError, message
		case isDeniedCode(code):
			if m := deniedAction.FindStringSubmatch(api.ErrorMessage()); m != nil {
				return model.GapDenied, "The credentials may not call " + m[1] + "."
			}
			return model.GapDenied, "AWS refused the call (" + code + ")" + during(call) + "."
		case unavailableCodes[code]:
			return model.GapUnavailable, "The service is not available for this account in this region (" + code + ")."
		case throttleCodes[code]:
			return model.GapError, "Throttled by AWS (" + code + ")" + during(call) + " after all retries; the resources here are not listed."
		}
		if httpStatus(err) == 403 {
			return model.GapDenied, "AWS refused the call (" + code + ")" + during(call) + "."
		}
		return model.GapError, shorten(strings.TrimSpace("Failed"+during(call)) + ": " + code + ": " + api.ErrorMessage())
	}

	var notFound *awssdk.EndpointNotFoundError
	if errors.As(err, &notFound) || strings.Contains(err.Error(), "failed to resolve service endpoint") {
		return model.GapUnavailable, "The service has no endpoint in this region."
	}
	var dns *net.DNSError
	if errors.As(err, &dns) && dns.IsNotFound {
		switch {
		case c.transient(ctx, err):
			return model.GapError, "Temporary DNS failure" + during(call) + "; the resources here are not listed. Scan again."
		case c.isReachable(ctx, region):
			return model.GapUnavailable, "The service has no endpoint in this region."
		}
		return model.GapError, "Network failure" + during(call) + ": AWS host names do not resolve."
	}
	if httpStatus(err) == 403 {
		return model.GapDenied, "AWS refused the call (HTTP 403)" + during(call) + "."
	}
	return model.GapError, shorten("Failed" + during(call) + ": " + rootMessage(err))
}

func (c *classifier) isReachable(ctx context.Context, region string) bool {
	if c.reachable == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if v, ok := c.probe[region]; ok {
		return v
	}
	v := c.reachable(ctx, region)
	c.probe[region] = v
	return v
}

// resolvesSTS is the default reachability probe: STS has an endpoint in every region.
func resolvesSTS(ctx context.Context, region string) bool {
	if region == "" || region == globalRegion {
		region = globalConfigRegion
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupHost(ctx, "sts."+region+".amazonaws.com")
	return err == nil && len(addrs) > 0
}

// resolvesHost is the default check that a host name resolves. It asks twice before giving up.
func resolvesHost(ctx context.Context, host string) bool {
	for try := 0; try < 2; try++ {
		lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		addrs, err := net.DefaultResolver.LookupHost(lctx, host)
		cancel()
		if err == nil && len(addrs) > 0 {
			return true
		}
		if ctx.Err() != nil {
			return false
		}
	}
	return false
}

func isDeniedCode(code string) bool {
	if deniedCodes[code] {
		return true
	}
	return strings.Contains(code, "AccessDenied") || strings.Contains(code, "Unauthorized") ||
		strings.Contains(code, "NotAuthorized")
}

func httpStatus(err error) int {
	var re *awshttp.ResponseError
	if errors.As(err, &re) {
		return re.HTTPStatusCode()
	}
	return 0
}

// operationOf returns "<service> <operation>" when the error comes from an SDK call.
func operationOf(err error) string {
	var oe *smithy.OperationError
	if errors.As(err, &oe) {
		return strings.TrimSpace(oe.Service() + " " + oe.Operation())
	}
	return ""
}

func during(call string) string {
	if call == "" {
		return ""
	}
	return " in " + call
}

// rootMessage returns the innermost error text, which is the part a person can act on.
func rootMessage(err error) string {
	for {
		next := errors.Unwrap(err)
		if next == nil {
			return err.Error()
		}
		err = next
	}
}

// shorten keeps gap messages to one readable line.
func shorten(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	const max = 240
	if r := []rune(s); len(r) > max {
		s = string(r[:max]) + "..."
	}
	return s
}
