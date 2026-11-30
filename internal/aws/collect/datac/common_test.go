package datac

import (
	"context"
	"errors"
	"testing"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/cw"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

func TestShareAddsUpExactly(t *testing.T) {
	// S3 Standard eu-central-1 tiers: 60,000 GB = 51,200 x 0.0245 + 8,800 x 0.0235 = 1254.40 + 206.80 = 1461.20
	p := price.Price{USD: 0.0245, Tiers: []price.Tier{{Begin: 0, End: 51200, USD: 0.0245}, {Begin: 51200, End: 512000, USD: 0.0235},
		{Begin: 512000, Last: true, USD: 0.0225}}}
	shares, total, cost := share(p, []float64{40000, 20000, 0, -5})
	if total != 60000 || cost != 1_461_200_000 {
		t.Fatalf("total %v cost %d", total, cost)
	}
	// two thirds and one third of 1,461,200,000 micro-dollars; the odd micro goes to the larger remainder
	want := []model.Micros{974_133_333, 487_066_667, 0, 0}
	var sum model.Micros
	for i := range want {
		if shares[i] != want[i] {
			t.Errorf("share %d = %d, want %d", i, shares[i], want[i])
		}
		sum += shares[i]
	}
	if sum != cost {
		t.Errorf("shares sum to %d, want %d", sum, cost)
	}
}

func TestShareManySmallAndEmpty(t *testing.T) {
	p := price.Price{USD: 0.1, Tiers: []price.Tier{{Begin: 0, Last: true, USD: 0.1}}}
	q := []float64{1, 1, 1, 1, 1, 1, 1} // 7 x 0.1 = 0.70 -> 700,000 micros, 100,000 each
	shares, _, cost := share(p, q)
	var sum model.Micros
	for _, s := range shares {
		sum += s
	}
	if cost != 700_000 || sum != cost {
		t.Fatalf("cost %d sum %d", cost, sum)
	}
	q3 := []float64{1, 1, 1} // 3 x 0.1/3: total 0.1 -> 100,000 micros -> 33,334 + 33,333 + 33,333
	p3 := price.Price{USD: 0.1 / 3, Tiers: []price.Tier{{Begin: 0, Last: true, USD: 0.1 / 3}}}
	shares, _, cost = share(p3, q3)
	if cost != 100_000 || shares[0]+shares[1]+shares[2] != cost || shares[0] != 33_334 || shares[2] != 33_333 {
		t.Fatalf("uneven split: %v cost %d", shares, cost)
	}
	shares, total, cost := share(p, []float64{0, 0})
	if total != 0 || cost != 0 || shares[0] != 0 || shares[1] != 0 {
		t.Fatalf("empty: %v %v %d", shares, total, cost)
	}
	if s, _, _ := share(p, nil); len(s) != 0 {
		t.Fatalf("nil input gave %v", s)
	}
}

func TestPercentile(t *testing.T) {
	vals := make([]float64, 200)
	for i := range vals {
		vals[i] = float64(200 - i) // 200..1, unsorted on purpose
	}
	// nearest rank: ceil(0.995 x 200) = 199 -> the 199th smallest value = 199
	if v, ok := percentile(vals, 99.5); !ok || v != 199 {
		t.Fatalf("p99.5 = %v %v", v, ok)
	}
	if v, _ := percentile([]float64{7}, 99.5); v != 7 {
		t.Fatalf("single = %v", v)
	}
	if _, ok := percentile(nil, 99.5); ok {
		t.Fatal("empty slice must not give a percentile")
	}
}

func TestFormatting(t *testing.T) {
	cases := map[float64]string{0.115: "$0.115", 0.0000002: "$0.0000002", 6: "$6.00", 0.1: "$0.10", 1461.2: "$1461.20"}
	for in, want := range cases {
		if got := usd(in); got != want {
			t.Errorf("usd(%v) = %q, want %q", in, got, want)
		}
	}
	nums := map[float64]string{100: "100", 12.5: "12.5", 0.3333333: "0.333", 51200: "51200", 0: "0"}
	for in, want := range nums {
		if got := num(in); got != want {
			t.Errorf("num(%v) = %q, want %q", in, got, want)
		}
	}
	p := price.Price{Tiers: []price.Tier{{Begin: 0, End: 25, USD: 0}, {Begin: 25, Last: true, USD: 0.25}}}
	if got := tiersText(p); got != "0 to 25 at $0.00, above 25 at $0.25" {
		t.Errorf("tiersText = %q", got)
	}
}

func TestUnitCheck(t *testing.T) {
	ok := []struct {
		unit string
		kind unitKind
	}{{"Hrs", unitHour}, {"hours", unitHour}, {"Hour", unitHour}, {"GB-Mo", unitGBMonth}, {"GB-month", unitGBMonth},
		{"GB-months", unitGBMonth}, {"IOPS-Mo", unitIOPSMonth}, {"MBPS-Mo", unitMBPSMonth}, {"MiBps-Mo", unitMiBPSMonth},
		{"ReadCapacityUnit-Hrs", unitRCUHour}, {"WriteCapacityUnit-Hrs", unitWCUHour}}
	for _, c := range ok {
		if !unitMatches(c.unit, c.kind) {
			t.Errorf("%q should match kind %d", c.unit, c.kind)
		}
	}
	bad := []struct {
		unit string
		kind unitKind
	}{{"GB-Mo", unitHour}, {"Hrs", unitGBMonth}, {"", unitHour}, {"GiBps-mo", unitMBPSMonth}, {"IOs", unitIOPSMonth}}
	for _, c := range bad {
		if unitMatches(c.unit, c.kind) {
			t.Errorf("%q must not match kind %d", c.unit, c.kind)
		}
	}
	if _, reason := checkUnit(price.Price{USD: 1, Unit: "GB"}, unitGBMonth, "x"); reason == "" {
		t.Error("a per-GB price must be refused where a GB-month price is needed")
	}
}

func TestGapDedupAndStatus(t *testing.T) {
	e, gaps := testEnv("eu-central-1", newPricer(), newMetrics())
	s := newScope(e, "rds")
	s.gap(model.GapError, "same")
	s.gap(model.GapError, "same")
	s.gap(model.GapDenied, "other")
	if len(*gaps) != 2 || (*gaps)[0].Scope != "eu-central-1 / rds" {
		t.Fatalf("gaps = %+v", *gaps)
	}
	if gapStatus(apiErr{"AccessDeniedException"}) != model.GapDenied || gapStatus(apiErr{"Throttling"}) != model.GapError ||
		gapStatus(errors.New("x")) != model.GapError {
		t.Fatal("gap status classification")
	}
	if errText(apiErr{"AccessDenied"}) != "AccessDenied" || errText(context.DeadlineExceeded) != "timed out" ||
		errText(errors.New("dial tcp 192.0.2.1: secret")) != "request failed" {
		t.Fatal("errText must only expose the API error code")
	}
	// a collector without a Gap callback must not panic
	newScope(&collect.Env{Region: "x"}, "y").gap(model.GapError, "z")
}

func TestMetricErrorsBecomeGapsAndReasons(t *testing.T) {
	m := newMetrics()
	e, gaps := testEnv("eu-central-1", newPricer(), m)
	s := newScope(e, "rds")
	m.errs[mk("eu-central-1", "AWS/RDS", "A")] = cw.ErrBudget
	m.errs[mk("eu-central-1", "AWS/RDS", "B")] = apiErr{"AccessDenied"}
	if _, err := s.metric(context.Background(), cw.ForCost, cw.Request{Namespace: "AWS/RDS", Metric: "A"}); !errors.Is(err, cw.ErrBudget) {
		t.Fatalf("err = %v", err)
	}
	if _, err := s.metric(context.Background(), cw.ForCost, cw.Request{Namespace: "AWS/RDS", Metric: "B"}); err == nil {
		t.Fatal("want error")
	}
	wantGap(t, *gaps, model.GapSkipped, "budget")
	wantGap(t, *gaps, model.GapDenied, "AWS/RDS B")
	m.mode = "off"
	if _, err := s.metric(context.Background(), cw.ForCost, cw.Request{Namespace: "AWS/RDS", Metric: "C"}); !errors.Is(err, cw.ErrDisabled) {
		t.Fatalf("err = %v", err)
	}
	if len(*gaps) != 2 {
		t.Fatalf("disabled metrics must not create a gap: %+v", *gaps)
	}
	// no metric reader at all behaves like disabled
	e.Metrics = nil
	if _, err := s.metric(context.Background(), cw.ForCost, cw.Request{}); !errors.Is(err, cw.ErrDisabled) {
		t.Fatalf("err = %v", err)
	}
}

func TestCollectorsRegistered(t *testing.T) {
	want := map[string]bool{"rds": false, "s3": true, "dynamodb": false, "elasticache": false, "opensearch": false, "efs": false}
	seen := map[string]bool{}
	for _, c := range collect.Collectors() {
		global, ok := want[c.Name]
		if !ok {
			continue
		}
		seen[c.Name] = true
		if c.Global != global || c.Run == nil {
			t.Errorf("collector %s: global=%v run nil=%v", c.Name, c.Global, c.Run == nil)
		}
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("collector %s is not registered", name)
		}
	}
}
