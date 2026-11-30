// Package datac holds the AWS collectors for data services: RDS and Aurora, S3, DynamoDB, ElastiCache, OpenSearch and
// EFS. Every collector only calls List/Describe/Get APIs, never reads stored data (no ListObjects, Scan or Query),
// reads prices only through collect.Env.Price and metric datapoints only through collect.Env.Metrics.
//
// Pricing rule used throughout the package: a resource either carries every configuration component the package
// knows how to price, or it carries NotPricedReason and no list line. Usage-based extras that are left out on purpose
// (requests, I/O, backups, data transfer) are named in the Note of a line.
package datac

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/cw"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

const (
	// usageBased is the reason for services that version 1 lists but does not price (wording fixed by SPEC.md).
	usageBased = "Usage-based; CostMap does not price it yet."
	// bytesPerGB is the divisor from bytes to the GB of a GB-month price (2^30, see docs/research/aws-pricing.md 3.12).
	bytesPerGB = 1 << 30
	// workers bounds per-resource fan-out calls (DescribeTable, metric reads).
	workers = 6
)

// scope carries what one collector run needs and de-duplicates the gaps it reports.
type scope struct {
	e    *collect.Env
	name string

	mu   sync.Mutex
	seen map[string]bool
}

func newScope(e *collect.Env, name string) *scope {
	return &scope{e: e, name: name, seen: map[string]bool{}}
}

// gap records something this collector could not see. The same message is reported once.
func (s *scope) gap(status model.GapStatus, msg string) {
	s.mu.Lock()
	dup := s.seen[msg]
	s.seen[msg] = true
	s.mu.Unlock()
	if dup || s.e.Gap == nil {
		return
	}
	s.e.Gap(model.Gap{Scope: s.e.Region + " / " + s.name, Status: status, Message: msg})
}

// now returns the scan clock in UTC.
func (s *scope) now() time.Time {
	if s.e.Now == nil {
		return time.Now().UTC()
	}
	return s.e.Now().UTC()
}

// unitKind is the meaning a price unit must have for a formula to be valid.
type unitKind int

const (
	unitHour unitKind = iota
	unitGBMonth
	unitIOPSMonth
	unitMBPSMonth
	unitMiBPSMonth
	unitRCUHour
	unitWCUHour
)

// unitSpellings lists the spellings seen in the price list for each meaning (aws-pricing.md section 3, rule 8).
var unitSpellings = map[unitKind][]string{
	unitHour:       {"hrs", "hours", "hour"},
	unitGBMonth:    {"gb-mo", "gb-month", "gb-months"},
	unitIOPSMonth:  {"iops-mo"},
	unitMBPSMonth:  {"mbps-mo"},
	unitMiBPSMonth: {"mibps-mo"},
	unitRCUHour:    {"readcapacityunit-hrs"},
	unitWCUHour:    {"writecapacityunit-hrs"},
}

func unitMatches(unit string, kind unitKind) bool {
	u := strings.ToLower(strings.TrimSpace(unit))
	for _, s := range unitSpellings[kind] {
		if u == s {
			return true
		}
	}
	return false
}

// lookup returns the price for q, or the reason to show when there is no usable price. what names the thing priced.
// A price whose unit does not have the expected meaning is refused: the formula would be wrong.
func (s *scope) lookup(ctx context.Context, q price.Query, kind unitKind, what string) (price.Price, string) {
	p, err := s.rawLookup(ctx, q)
	if err != nil {
		return price.Price{}, collect.NotPriced(what, err)
	}
	return checkUnit(p, kind, what)
}

func (s *scope) rawLookup(ctx context.Context, q price.Query) (price.Price, error) {
	if s.e.Price == nil {
		return price.Price{}, errors.New("no price source configured")
	}
	if q.Region == "" {
		q.Region = s.e.Region
	}
	return s.e.Price.Lookup(ctx, q)
}

func checkUnit(p price.Price, kind unitKind, what string) (price.Price, string) {
	if !unitMatches(p.Unit, kind) {
		return price.Price{}, fmt.Sprintf("The list price for %s has the unexpected unit %q; not guessing.", what, p.Unit)
	}
	if p.USD < 0 || math.IsNaN(p.USD) || math.IsInf(p.USD, 0) {
		return price.Price{}, "The list price for " + what + " is not a valid number."
	}
	return p, ""
}

// metric reads datapoints through Env.Metrics. A used-up budget and unexpected errors are recorded as gaps; the
// caller still gets the error and must not treat missing data as zero.
func (s *scope) metric(ctx context.Context, class cw.Class, r cw.Request) ([]cw.Point, error) {
	if s.e.Metrics == nil {
		return nil, cw.ErrDisabled
	}
	if r.Region == "" {
		r.Region = s.e.Region
	}
	pts, err := s.e.Metrics.Get(ctx, class, r)
	switch {
	case err == nil:
		sort.Slice(pts, func(i, j int) bool { return pts[i].Time.Before(pts[j].Time) })
		return pts, nil
	case errors.Is(err, cw.ErrDisabled):
	case errors.Is(err, cw.ErrBudget):
		s.gap(model.GapSkipped, "Metric request budget used up; some metrics were not read.")
	default:
		s.gap(gapStatus(err), "Metric "+r.Namespace+" "+r.Metric+" could not be read ("+errText(err)+").")
	}
	return nil, err
}

// metricReason turns a metric error into a not-priced reason. what is a noun phrase such as "storage size".
func metricReason(what string, err error) string {
	switch {
	case errors.Is(err, cw.ErrDisabled):
		return "The " + what + " comes from a CloudWatch metric and metrics are switched off for this scan."
	case errors.Is(err, cw.ErrBudget):
		return "The " + what + " comes from a CloudWatch metric and the metric request budget of this scan is used up."
	}
	return "The " + what + " metric could not be read."
}

// errorCoder is implemented by AWS API errors (smithy.APIError).
type errorCoder interface{ ErrorCode() string }

// errText returns a short, safe description of an error: the API error code when there is one.
func errText(err error) string {
	var ec errorCoder
	if errors.As(err, &ec) && ec.ErrorCode() != "" {
		return ec.ErrorCode()
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	}
	return "request failed"
}

// gapStatus classifies an error from a secondary call.
func gapStatus(err error) model.GapStatus {
	var ec errorCoder
	if errors.As(err, &ec) {
		switch ec.ErrorCode() {
		case "AccessDenied", "AccessDeniedException", "UnauthorizedOperation", "AuthorizationError",
			"AuthorizationErrorException":
			return model.GapDenied
		}
	}
	return model.GapError
}

// parallel runs fn(i) for i in [0,n) with at most workers goroutines and waits for all of them.
func parallel(n int, fn func(i int)) {
	if n <= 0 {
		return
	}
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			fn(i)
		}(i)
	}
	wg.Wait()
}

// usd formats a unit price without losing small values.
func usd(v float64) string {
	s := strconv.FormatFloat(v, 'f', 10, 64)
	s = strings.TrimRight(s, "0")
	if strings.HasSuffix(s, ".") {
		s += "0"
	}
	if i := strings.IndexByte(s, '.'); i >= 0 && len(s)-i-1 < 2 {
		s += "0"
	}
	return "$" + s
}

// num formats a quantity with up to three decimals.
func num(v float64) string {
	s := strconv.FormatFloat(v, 'f', 3, 64)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	return s
}

// tiersText describes the tiers of a price, for example "0 to 51200 at $0.023, above 51200 at $0.022".
func tiersText(p price.Price) string {
	if len(p.Tiers) == 0 {
		return usd(p.USD)
	}
	parts := make([]string, 0, len(p.Tiers))
	for _, t := range p.Tiers {
		if t.Last {
			parts = append(parts, fmt.Sprintf("above %s at %s", num(t.Begin), usd(t.USD)))
		} else {
			parts = append(parts, fmt.Sprintf("%s to %s at %s", num(t.Begin), num(t.End), usd(t.USD)))
		}
	}
	return strings.Join(parts, ", ")
}

// tiered reports whether a price has more than one tier, so that it must be computed on the account total.
func tiered(p price.Price) bool { return len(p.Tiers) > 1 }

// share splits the cost of the sum of quantities, priced with p (walking its tiers), between the quantities in
// proportion to their size. The shares add up exactly to the rounded total. Negative quantities count as zero.
func share(p price.Price, quantities []float64) (shares []model.Micros, total float64, cost model.Micros) {
	shares = make([]model.Micros, len(quantities))
	for _, q := range quantities {
		if q > 0 {
			total += q
		}
	}
	if total <= 0 {
		return shares, 0, 0
	}
	cost = model.FromFloat(p.Cost(total))
	type rem struct {
		i    int
		frac float64
	}
	rems := make([]rem, 0, len(quantities))
	var given model.Micros
	for i, q := range quantities {
		if q <= 0 {
			continue
		}
		exact := float64(cost) * q / total
		fl := math.Floor(exact)
		shares[i] = model.Micros(fl)
		given += shares[i]
		rems = append(rems, rem{i, exact - fl})
	}
	sort.SliceStable(rems, func(a, b int) bool { return rems[a].frac > rems[b].frac })
	for k := 0; given < cost && len(rems) > 0; k++ {
		shares[rems[k%len(rems)].i]++
		given++
	}
	return shares, total, cost
}

// percentile returns the nearest-rank percentile (0 < p <= 100) of values; ok is false for an empty slice.
func percentile(values []float64, p float64) (float64, bool) {
	if len(values) == 0 {
		return 0, false
	}
	v := append([]float64(nil), values...)
	sort.Float64s(v)
	idx := int(math.Ceil(p/100*float64(len(v)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(v) {
		idx = len(v) - 1
	}
	return v[idx], true
}

// utilisationWindow is the standard utilisation window: the last 14 days in hourly points, aligned to the hour.
func (s *scope) utilisationWindow() (start, end time.Time) {
	end = s.now().Truncate(time.Hour)
	return end.Add(-14 * 24 * time.Hour), end
}

// utilisation reads CPU and one more metric (hourly average and maximum over 14 days) and returns nil when neither
// has data. extraKey is the prefix of the Usage.Extra keys, for example "connections".
func (s *scope) utilisation(ctx context.Context, namespace string, dims map[string]string, cpuMetric, extraMetric, extraKey string) *model.Usage {
	start, end := s.utilisationWindow()
	req := cw.Request{Namespace: namespace, Dimensions: dims, Stats: []string{"Average", "Maximum"}, Period: time.Hour,
		Start: start, End: end}
	u := &model.Usage{}
	var first, last time.Time
	span := func(pts []cw.Point) {
		for _, p := range pts {
			if first.IsZero() || p.Time.Before(first) {
				first = p.Time
			}
			if p.Time.After(last) {
				last = p.Time
			}
		}
	}
	req.Metric = cpuMetric
	if pts, err := s.metric(ctx, cw.ForUtilisation, req); err == nil && len(pts) > 0 {
		span(pts)
		sum, max := 0.0, math.Inf(-1)
		maxima := make([]float64, 0, len(pts))
		for _, p := range pts {
			sum += p.Average
			max = math.Max(max, p.Maximum)
			maxima = append(maxima, p.Maximum)
		}
		avg := sum / float64(len(pts))
		u.CPUAvg, u.CPUMax = &avg, &max
		if p99, ok := percentile(maxima, 99.5); ok {
			u.CPUP99 = &p99
		}
	}
	if extraMetric != "" {
		req.Metric = extraMetric
		if pts, err := s.metric(ctx, cw.ForUtilisation, req); err == nil && len(pts) > 0 {
			span(pts)
			sum, max := 0.0, math.Inf(-1)
			for _, p := range pts {
				sum += p.Average
				max = math.Max(max, p.Maximum)
			}
			u.Extra = map[string]float64{extraKey + "_avg": sum / float64(len(pts)), extraKey + "_max": max}
		}
	}
	if first.IsZero() {
		return nil
	}
	u.Days = int(math.Ceil((last.Sub(first) + time.Hour).Hours() / 24))
	if u.Days < 1 {
		u.Days = 1
	}
	return u
}

// latest returns the newest datapoint of a sorted slice.
func latest(pts []cw.Point) (cw.Point, bool) {
	if len(pts) == 0 {
		return cw.Point{}, false
	}
	return pts[len(pts)-1], true
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func i32(p *int32) int32 {
	if p == nil {
		return 0
	}
	return *p
}

func i64(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

func boolv(p *bool) bool { return p != nil && *p }

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// setAttr adds a non-empty attribute.
func setAttr(m map[string]string, k, v string) {
	if v != "" {
		m[k] = v
	}
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }

// gbText formats a size in GB for attributes.
func gbText(bytes float64) string { return num(bytes / bytesPerGB) }

// notIncluded builds the standard caveat sentence for left-out charges.
func notIncluded(things string) string { return "Not included: " + things + "." }
