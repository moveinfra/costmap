package netc

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/route53"
	r53types "github.com/aws/aws-sdk-go-v2/service/route53/types"

	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

type fakeZones struct {
	pages [][]r53types.HostedZone
	err   error
	calls int
}

func (f *fakeZones) ListHostedZones(context.Context, *route53.ListHostedZonesInput, ...func(*route53.Options)) (*route53.ListHostedZonesOutput, error) {
	if f.err != nil {
		return nil, f.err
	}
	i := f.calls
	f.calls++
	out := &route53.ListHostedZonesOutput{}
	if i < len(f.pages) {
		out.HostedZones = f.pages[i]
	}
	if i+1 < len(f.pages) {
		out.IsTruncated = true
		out.NextMarker = ptr("more")
	}
	return out, nil
}

func zones(from, n int) []r53types.HostedZone {
	var out []r53types.HostedZone
	for i := from; i < from+n; i++ {
		out = append(out, r53types.HostedZone{
			Id: ptr(fmt.Sprintf("/hostedzone/Z%03dEXAMPLE", i)), Name: ptr(fmt.Sprintf("zone%03d.example.com.", i)),
			ResourceRecordSetCount: ptr(int64(7)),
			Config:                 &r53types.HostedZoneConfig{PrivateZone: i%2 == 1, HostedZoneTier: r53types.HostedZoneTierStandard},
		})
	}
	return out
}

func globalEnv(p price.Pricer) testEnv {
	env := newEnv(p, nil)
	env.Region = "global"
	return env
}

func TestZonesFirstTier(t *testing.T) {
	pr := stdPrices()
	got, err := collectZones(context.Background(), globalEnv(pr).Env, &fakeZones{pages: [][]r53types.HostedZone{zones(0, 3)}})
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, got)
	rs := byID(t, got)
	if len(rs) != 3 {
		t.Fatalf("got %d zones", len(rs))
	}
	z := rs["arn:aws:route53:::hostedzone/Z001EXAMPLE"]
	if z.Kind != "aws.route53.hosted-zone" || z.Name != "zone001.example.com" || z.ShortID != "Z001EXAMPLE" || z.Region != "global" ||
		z.Type != "private" || z.Attrs["records"] != "7" {
		t.Errorf("zone: %+v", z)
	}
	if rs["arn:aws:route53:::hostedzone/Z000EXAMPLE"].Type != "public" {
		t.Error("zone 0 must be public")
	}
	for _, r := range got {
		l := r.Lines[0]
		// 3 zones x 0.50 = 1.50, 0.50 each
		if len(r.Lines) != 1 || l.Amount != 500_000 || l.Formula != "1 zone x $0.50" || l.Basis != model.BasisList || l.UnitPrice != 0.5 ||
			!strings.Contains(l.Source, "SKUZONE") || !strings.Contains(l.Note, "DNS queries") {
			t.Errorf("%s: %+v", r.ID, r.Lines)
		}
	}
	q := pr.queries[0]
	if len(pr.queries) != 1 || q.ServiceCode != "AmazonRoute53" || q.Region != "" || len(q.Filters) != 2 ||
		q.Filters["productFamily"] != "DNS Zone" || q.Filters["usagetype"] != "HostedZone" {
		t.Errorf("queries %+v", pr.queries)
	}
}

// 30 zones: 25 x 0.50 + 5 x 0.10 = 13.00 for the account, 13,000,000 micro-dollars / 30 = 433,333 remainder 10.
// Ten zones carry one extra micro-dollar so that the lines add up to exactly 13.00.
func TestZonesTierSharing(t *testing.T) {
	api := &fakeZones{pages: [][]r53types.HostedZone{zones(20, 10), zones(0, 20)}} // two pages, out of order
	got, err := collectZones(context.Background(), globalEnv(stdPrices()).Env, api)
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, got)
	if len(byID(t, got)) != 30 || api.calls != 2 {
		t.Fatalf("got %d zones in %d calls", len(got), api.calls)
	}
	var total model.Micros
	for i, r := range got {
		want := model.Micros(433_333)
		if i < 10 { // results are sorted by ID; the first ten carry the remainder
			want = 433_334
		}
		l := r.Lines[0]
		if l.Amount != want {
			t.Errorf("zone %d (%s): %d, want %d", i, r.ShortID, l.Amount, want)
		}
		if !strings.Contains(l.Formula, "30 zones in the account cost $13.00") || !strings.Contains(l.Formula, "shared equally") {
			t.Errorf("formula %q", l.Formula)
		}
		total += monthly(t, r)
	}
	if total != 13_000_000 {
		t.Errorf("total %d, want exactly 13000000", total)
	}
}

func TestZoneLinesBoundaries(t *testing.T) {
	p := stdPrices().prices["AmazonRoute53/HostedZone"]
	for _, c := range []struct {
		n     int
		total model.Micros
	}{
		{1, 500_000},      // 1 x 0.50
		{25, 12_500_000},  // 25 x 0.50, still inside the first tier
		{26, 12_600_000},  // 25 x 0.50 + 1 x 0.10
		{100, 20_000_000}, // 25 x 0.50 + 75 x 0.10
	} {
		var sum model.Micros
		lines := zoneLines(p, c.n, false)
		for _, l := range lines {
			sum += l.Amount
		}
		if len(lines) != c.n || sum != c.total {
			t.Errorf("%d zones: %d lines sum %d, want %d", c.n, len(lines), sum, c.total)
		}
		if lo, hi := lines[c.n-1].Amount, lines[0].Amount; hi-lo > 1 {
			t.Errorf("%d zones: shares differ by more than one micro-dollar (%d, %d)", c.n, lo, hi)
		}
		if shared := strings.Contains(lines[0].Formula, "shared equally"); shared != (c.n > 25) {
			t.Errorf("%d zones: formula %q", c.n, lines[0].Formula)
		}
	}
}

func TestZonesOtherTierAndMissingPrice(t *testing.T) {
	zs := zones(0, 2)
	zs[1].Config.HostedZoneTier = r53types.HostedZoneTierAdvanced
	zs = append(zs, r53types.HostedZone{Id: ptr("/hostedzone/Z900EXAMPLE"), Name: ptr("old.example.com.")}) // no Config at all
	got, err := collectZones(context.Background(), globalEnv(stdPrices()).Env, &fakeZones{pages: [][]r53types.HostedZone{zs}})
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, got)
	rs := byID(t, got)
	adv := rs["arn:aws:route53:::hostedzone/Z001EXAMPLE"]
	if !strings.Contains(adv.NotPricedReason, "tier ADVANCED") || len(adv.Lines) != 0 {
		t.Errorf("advanced zone: %+v", adv)
	}
	for _, id := range []string{"Z000EXAMPLE", "Z900EXAMPLE"} {
		r := rs["arn:aws:route53:::hostedzone/"+id]
		if monthly(t, r) != 500_000 || !strings.Contains(r.Lines[0].Note, "2 standard zones only") {
			t.Errorf("%s: %+v", id, r.Lines)
		}
	}

	t.Run("missing price", func(t *testing.T) {
		got, err := collectZones(context.Background(), globalEnv(&fakePricer{}).Env, &fakeZones{pages: [][]r53types.HostedZone{zones(0, 2)}})
		if err != nil {
			t.Fatal(err)
		}
		checkInvariants(t, got)
		for _, r := range got {
			if r.NotPricedReason != "No list price found for a Route 53 hosted zone." || len(r.Lines) != 0 {
				t.Errorf("%+v", r)
			}
		}
	})
	t.Run("no zones, no lookup", func(t *testing.T) {
		pr := stdPrices()
		got, err := collectZones(context.Background(), globalEnv(pr).Env, &fakeZones{})
		if err != nil || len(got) != 0 || len(pr.queries) != 0 {
			t.Errorf("got %v, %v, %d lookups", got, err, len(pr.queries))
		}
	})
	t.Run("list denied", func(t *testing.T) {
		got, err := collectZones(context.Background(), globalEnv(stdPrices()).Env, &fakeZones{err: apiErr{"AccessDenied"}})
		if err == nil || got != nil {
			t.Fatalf("got %v, %v", got, err)
		}
	})
}
