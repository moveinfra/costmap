// Package miscc holds the AWS collectors for containers, serverless, messaging, keys, secrets and logs: EKS, ECS,
// Lambda, CloudWatch log groups, KMS keys, Secrets Manager secrets, ECR repositories, SQS queues and SNS topics.
// Every collector only lists and describes. Sensitive fields (Lambda environment variables, ECS task overrides and
// containers, EKS certificate data, descriptions and all tags except collect.GroupTags) are never copied out of the
// SDK structs. See docs/research/aws-inventory.md and docs/research/aws-pricing.md sections 5.12 to 5.14, 5.17, 5.18.
package miscc

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aws/smithy-go"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

// usageBased is the reason shown for services that version 1 lists but does not price (SPEC.md, provider behaviour).
const usageBased = "Usage-based; CostMap does not price it yet."

// providerID is the value of model.Resource.Provider for everything in this package.
const providerID = "aws"

// Accepted spellings of price units, lower case. The price list is not consistent (aws-pricing.md section 3, rule 8).
var (
	unitsHour    = []string{"hrs", "hours", "hour"}
	unitsGBMonth = []string{"gb-mo", "gb-month", "gb-months"}
	unitsKey     = []string{"keys"}
	unitsSecret  = []string{"secrets"}
)

// lookup asks the pricer for one price and refuses answers that cannot be right: a unit we did not expect or a price
// that is not positive. The caller turns the error into a "not priced" reason; it never becomes a zero.
func lookup(ctx context.Context, e *collect.Env, q price.Query, units []string) (price.Price, error) {
	if e.Price == nil {
		return price.Price{}, errors.New("no price source")
	}
	p, err := e.Price.Lookup(ctx, q)
	if err != nil {
		return price.Price{}, err
	}
	ok := false
	for _, u := range units {
		if strings.EqualFold(strings.TrimSpace(p.Unit), u) {
			ok = true
			break
		}
	}
	if !ok {
		return price.Price{}, fmt.Errorf("unexpected price unit %q", p.Unit)
	}
	if !(p.USD > 0) {
		return price.Price{}, errors.New("the list price is not a positive number")
	}
	return p, nil
}

// priceResult remembers one lookup so that a collector asks for each price once per run.
type priceResult struct {
	done bool
	p    price.Price
	err  error
}

func (r *priceResult) get(ctx context.Context, e *collect.Env, q price.Query, units []string) (price.Price, error) {
	if !r.done {
		r.p, r.err = lookup(ctx, e, q, units)
		r.done = true
	}
	return r.p, r.err
}

// gap records something a collector could not see. The message carries the API error code only, never the raw error
// text, which can contain identifiers.
func gap(e *collect.Env, collector string, status model.GapStatus, message string) {
	if e.Gap == nil {
		return
	}
	e.Gap(model.Gap{Scope: e.Region + " / " + collector, Status: status, Message: message})
}

// itemGap records a failed call for a part of a collector's work and picks the status from the error.
func itemGap(e *collect.Env, collector, what string, err error) {
	status := model.GapPartial
	if isDenied(err) {
		status = model.GapDenied
	}
	gap(e, collector, status, what+": "+errCode(err)+".")
}

// errCode returns the API error code of err, or a fixed phrase when there is none.
func errCode(err error) string {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) && apiErr.ErrorCode() != "" {
		return apiErr.ErrorCode()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timed out"
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	return "request failed"
}

// isDenied reports whether err is an access-denied answer.
func isDenied(err error) bool {
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	c := apiErr.ErrorCode()
	return strings.Contains(c, "AccessDenied") || strings.Contains(c, "Unauthorized") || strings.Contains(c, "NotAuthorized")
}

// tagsFromMap keeps Name and the grouping tags of a tag map.
func tagsFromMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	return collect.KeepTags(func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	})
}

// setAttr stores a fact for the detail panel unless it is empty.
func setAttr(m map[string]string, key, value string) {
	if value != "" {
		m[key] = value
	}
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func day(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02")
}

func timePtr(t *time.Time) *time.Time {
	if t == nil || t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

// lastSegment returns the part of s after the last sep.
func lastSegment(s, sep string) string {
	if i := strings.LastIndex(s, sep); i >= 0 {
		return s[i+len(sep):]
	}
	return s
}

// chunks splits items into slices of at most n.
func chunks(items []string, n int) [][]string {
	var out [][]string
	for len(items) > n {
		out = append(out, items[:n])
		items = items[n:]
	}
	if len(items) > 0 {
		out = append(out, items)
	}
	return out
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
