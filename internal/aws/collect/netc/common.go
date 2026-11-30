// Package netc holds the AWS network collectors: public IPv4 addresses, NAT gateways, load balancers, VPC endpoints,
// Route 53 hosted zones, transit gateways, Site-to-Site VPN connections and CloudFront distributions.
//
// Every collector only calls List/Describe APIs. Prices come from Env.Price and metrics from Env.Metrics. Where
// docs/research marks a price or a metric as not verified, the collector does not guess: it either leaves the
// resource "not priced" with a reason, or labels the line as an estimate in its note.
package netc

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/cw"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

const (
	providerID = "aws"

	// bytesPerGB converts CloudWatch byte counts to GB. The research note could not verify whether AWS bills a GB as
	// 2^30 or 10^9 bytes outside S3, so every line that uses it says so.
	bytesPerGB = 1 << 30

	usageDays   = 30
	usageWindow = "last 30 days"

	// notPricedYet is the reason for services that version 1 lists but does not price.
	notPricedYet = "Usage-based; CostMap does not price it yet."
)

// errNoPricer is returned when a collector runs without a price source.
var errNoPricer = errors.New("no price source configured")

// errTieredHourly is returned when the price list has volume tiers for a charge that CostMap bills by the hour. An
// hourly line multiplies one price by 730 hours, which would be wrong for a tiered price.
var errTieredHourly = errors.New("the price list has tiered prices for an hourly charge, which CostMap does not expect")

// lookup asks the pricer for one price. A missing pricer is an error, never a zero price, and so is an answer whose
// price is zero in every tier: a list line of $0.00 would be a silent zero.
func lookup(ctx context.Context, e *collect.Env, q price.Query) (price.Price, error) {
	if e.Price == nil {
		return price.Price{}, errNoPricer
	}
	p, err := e.Price.Lookup(ctx, q)
	if err != nil {
		return price.Price{}, err
	}
	if !(maxUSD(p) > 0) {
		return price.Price{}, fmt.Errorf("the price list returned a zero price: %w", price.ErrNoPrice)
	}
	return p, nil
}

// maxUSD returns the highest unit price of p over all its tiers.
func maxUSD(p price.Price) float64 {
	m := p.USD
	for _, t := range p.Tiers {
		if t.USD > m {
			m = t.USD
		}
	}
	return m
}

// isFlat reports whether p has one price for every quantity.
func isFlat(p price.Price) bool {
	if len(p.Tiers) > 1 {
		return false
	}
	return len(p.Tiers) == 0 || p.Tiers[0].USD == p.USD
}

// priceMemo remembers price lookups for the length of one collector run, so that a region with many resources of the
// same shape asks once.
type priceMemo struct {
	ctx  context.Context
	env  *collect.Env
	seen map[string]memoEntry
}

type memoEntry struct {
	p   price.Price
	err error
}

func newPriceMemo(ctx context.Context, e *collect.Env) *priceMemo {
	return &priceMemo{ctx: ctx, env: e, seen: map[string]memoEntry{}}
}

func (m *priceMemo) get(key string, q price.Query) (price.Price, error) {
	if v, ok := m.seen[key]; ok {
		return v.p, v.err
	}
	p, err := lookup(m.ctx, m.env, q)
	m.seen[key] = memoEntry{p, err}
	return p, err
}

// hourly is get for a price that goes into collect.HourlyLine: it refuses a tiered price. Per-GB and per-zone
// prices, which may be tiered, go through get and are priced with price.Cost.
func (m *priceMemo) hourly(key string, q price.Query) (price.Price, error) {
	p, err := m.get(key, q)
	if err != nil {
		return price.Price{}, err
	}
	if !isFlat(p) {
		return price.Price{}, errTieredHourly
	}
	return p, nil
}

// arn builds an ARN in the collector's region and account.
func arn(e *collect.Env, service, resource string) string {
	return collect.ARN(e.Partition, service, e.Region, e.AccountID, resource)
}

// now returns the injected clock's time, or the wall clock when none was injected.
func now(e *collect.Env) time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

// gap records something a collector could not see. It is safe when Env.Gap is nil.
func gap(e *collect.Env, collector string, status model.GapStatus, message string) {
	if e.Gap == nil {
		return
	}
	e.Gap(model.Gap{Scope: e.Region + " / " + collector, Status: status, Message: message})
}

// errCode returns the API error code of err ("AccessDenied", "UnauthorizedOperation", ...) or "" when err carries
// none. Only the code is ever shown: full AWS error texts can contain caller ARNs and request ids.
func errCode(err error) string {
	var coded interface{ ErrorCode() string }
	if errors.As(err, &coded) {
		return coded.ErrorCode()
	}
	return ""
}

// isDenied reports whether err is an access-denied answer.
func isDenied(err error) bool {
	c := errCode(err)
	return strings.Contains(c, "AccessDenied") || strings.Contains(c, "UnauthorizedOperation") ||
		strings.Contains(c, "NotAuthorized") || strings.Contains(c, "AuthorizationError")
}

// gapForError records a failed secondary call as a gap with a message that is safe to show.
func gapForError(e *collect.Env, collector, what string, err error) {
	status := model.GapPartial
	if isDenied(err) {
		status = model.GapDenied
	}
	msg := what + " failed"
	if c := errCode(err); c != "" {
		msg += " (" + c + ")"
	}
	gap(e, collector, status, msg+".")
}

// ec2Tags keeps only the Name and grouping tags of an EC2 tag list.
func ec2Tags(tags []ec2types.Tag) map[string]string {
	if len(tags) == 0 {
		return nil
	}
	m := make(map[string]string, len(tags))
	for _, t := range tags {
		if t.Key != nil && t.Value != nil {
			m[*t.Key] = *t.Value
		}
	}
	return collect.KeepTags(func(k string) (string, bool) { v, ok := m[k]; return v, ok })
}

// str dereferences a string pointer; nil gives "".
func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// attrs builds an attribute map from key/value pairs, leaving out empty values. It returns nil when nothing is left.
func attrs(kv ...string) map[string]string {
	out := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] != "" {
			out[kv[i]] = kv[i+1]
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// usageRange returns the measured window: the last 30 days, aligned to the hour.
func usageRange(e *collect.Env) (start, end time.Time) {
	end = now(e).UTC().Truncate(time.Hour)
	return end.Add(-usageDays * 24 * time.Hour), end
}

// metricSum reads the Sum of one metric over the last 30 days in daily points. points is the number of datapoints that
// came back: zero means CloudWatch has no data, which the caller must not present as "zero usage".
func metricSum(ctx context.Context, e *collect.Env, namespace, metric string, dims map[string]string) (sum float64, points int, err error) {
	if e.Metrics == nil {
		return 0, 0, cw.ErrDisabled
	}
	start, end := usageRange(e)
	pts, err := e.Metrics.Get(ctx, cw.ForCost, cw.Request{
		Region: e.Region, Namespace: namespace, Metric: metric, Dimensions: dims,
		Stats: []string{"Sum"}, Period: 24 * time.Hour, Start: start, End: end,
	})
	if err != nil {
		return 0, 0, err
	}
	for _, p := range pts {
		if math.IsNaN(p.Sum) || math.IsInf(p.Sum, 0) || p.Sum < 0 {
			continue
		}
		sum += p.Sum
		points++
	}
	return sum, points, nil
}

// metricFailure explains why a usage metric could not be read and records a gap when the reason is not simply
// "metrics are switched off". The returned sentence goes into the note of the resource's fixed line. budgetSeen makes
// one collector run report an exhausted budget once, not once per resource.
func metricFailure(e *collect.Env, collector, what string, err error, budgetSeen *bool) string {
	switch {
	case errors.Is(err, cw.ErrDisabled):
		return what + " was not measured because metrics are switched off for this scan."
	case errors.Is(err, cw.ErrBudget):
		if budgetSeen == nil || !*budgetSeen {
			gap(e, collector, model.GapSkipped, what+" was not measured for some resources: the metric request budget of this scan is used up.")
		}
		if budgetSeen != nil {
			*budgetSeen = true
		}
		return what + " was not measured: the metric request budget of this scan is used up."
	default:
		gapForError(e, collector, "Reading the metric for "+strings.ToLower(what), err)
		return what + " could not be measured: the CloudWatch request failed."
	}
}

// joinNotes joins the non-empty sentences with a space.
func joinNotes(parts ...string) string {
	var keep []string
	for _, p := range parts {
		if p != "" {
			keep = append(keep, p)
		}
	}
	return strings.Join(keep, " ")
}

// money formats an amount in USD for a formula.
func money(v float64) string {
	s := fmt.Sprintf("%.6f", v)
	s = strings.TrimRight(s, "0")
	if i := strings.IndexByte(s, '.'); i >= 0 && len(s)-i-1 < 2 {
		s += strings.Repeat("0", 2-(len(s)-i-1))
	}
	return "$" + s
}

// quantity formats a number for a formula with up to three decimals.
func quantity(v float64) string {
	s := fmt.Sprintf("%.3f", v)
	return strings.TrimRight(strings.TrimRight(s, "0"), ".")
}

// crossesTier reports whether total lies beyond the first tier of p, which is when a per-resource price would be
// wrong and the account total has to be shared.
func crossesTier(p price.Price, total float64) bool {
	if len(p.Tiers) < 2 {
		return false
	}
	first := p.Tiers[0]
	return !first.Last && total > first.End
}

// sharedUsageLines prices measured quantities of several resources that share one tiered price. The account total is
// priced with the tiers and shared in proportion to each quantity (docs/research/aws-pricing.md, decision 6). While
// the total stays inside the first tier this is the plain "quantity x price" line.
func sharedUsageLines(component, unit string, p price.Price, quantities []float64, window string) []model.CostLine {
	total := 0.0
	for _, q := range quantities {
		total += q
	}
	out := make([]model.CostLine, len(quantities))
	shared := crossesTier(p, total)
	totalCost := p.Cost(total)
	for i, q := range quantities {
		l := collect.UsageLine(component, q, unit, p, window)
		if shared && total > 0 {
			amount := totalCost * q / total
			l.Amount = model.FromFloat(amount)
			l.UnitPrice = totalCost / total
			l.Formula = fmt.Sprintf("%s %s of %s %s in this region; the total costs %s at tiered prices and is shared by quantity",
				quantity(q), unit, quantity(total), unit, money(totalCost))
		}
		out[i] = l
	}
	return out
}

// sortResources orders resources by ID so that a scan is reproducible.
func sortResources(rs []model.Resource) {
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].ID < rs[j].ID })
}

// lower returns the lower-case form of an SDK enum value.
func lower[T ~string](v T) string { return strings.ToLower(string(v)) }
