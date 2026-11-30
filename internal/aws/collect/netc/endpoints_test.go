package netc

import (
	"context"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/moveinfra/costmap/internal/aws/cw"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

type fakeEndpoints struct {
	eps []ec2types.VpcEndpoint
	err error
}

func (f *fakeEndpoints) DescribeVpcEndpoints(context.Context, *ec2.DescribeVpcEndpointsInput, ...func(*ec2.Options)) (*ec2.DescribeVpcEndpointsOutput, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &ec2.DescribeVpcEndpointsOutput{VpcEndpoints: f.eps}, nil
}

func endpoint(id string, typ ec2types.VpcEndpointType, service string, subnets ...string) ec2types.VpcEndpoint {
	return ec2types.VpcEndpoint{
		VpcEndpointId: ptr(id), VpcEndpointType: typ, ServiceName: ptr(service), VpcId: ptr("vpc-1"),
		State: ec2types.State("available"), SubnetIds: subnets,
		Tags: []ec2types.Tag{{Key: ptr("Name"), Value: ptr("ep-" + id)}, {Key: ptr("note"), Value: ptr("hunter2")}},
	}
}

const (
	epARN    = "arn:aws:ec2:eu-central-1:123456789012:vpc-endpoint/"
	ecrSvc   = "com.amazonaws.eu-central-1.ecr.api"
	epMetric = "AWS/PrivateLinkEndpoints/BytesProcessed/"
)

func TestEndpoints(t *testing.T) {
	const gib = 1 << 30
	deleted := endpoint("vpce-gone", ec2types.VpcEndpointTypeInterface, ecrSvc, "subnet-a")
	deleted.State = ec2types.StateDeleted
	waiting := endpoint("vpce-wait", ec2types.VpcEndpointTypeInterface, "com.amazonaws.vpce.eu-central-1.vpce-svc-0123456789abcdef0", "subnet-a")
	waiting.State = ec2types.State("pendingAcceptance")
	noSubnets := endpoint("vpce-enis", ec2types.VpcEndpointTypeInterface, ecrSvc)
	noSubnets.NetworkInterfaceIds = []string{"eni-1", "eni-2"}
	empty := endpoint("vpce-empty", ec2types.VpcEndpointTypeInterface, ecrSvc)
	api := &fakeEndpoints{eps: []ec2types.VpcEndpoint{
		endpoint("vpce-ecr", ec2types.VpcEndpointTypeInterface, ecrSvc, "subnet-a", "subnet-b", "subnet-c"),
		endpoint("vpce-s3", ec2types.VpcEndpointTypeGateway, "com.amazonaws.eu-central-1.s3"),
		endpoint("vpce-fw", ec2types.VpcEndpointTypeGatewayLoadBalancer, "com.amazonaws.vpce.eu-central-1.vpce-svc-0fedcba9876543210", "subnet-a"),
		endpoint("vpce-lattice", ec2types.VpcEndpointTypeServiceNetwork, "", "subnet-a"),
		deleted, waiting, noSubnets, empty,
	}}
	m := &fakeMetrics{points: map[string][]cw.Point{
		// 10 GiB in three daily points.
		epMetric + "Interface," + ecrSvc + ",vpc-1,vpce-ecr": sums(4*gib, 5*gib, 1*gib),
	}}
	env := newEnv(stdPrices(), m)
	got, err := collectEndpoints(context.Background(), env.Env, api)
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, got)
	rs := byID(t, got)
	if len(rs) != 7 {
		t.Fatalf("got %d endpoints, want 7 (the deleted one is skipped)", len(rs))
	}

	ecr := rs[epARN+"vpce-ecr"]
	if len(ecr.Lines) != 2 {
		t.Fatalf("interface endpoint lines: %+v", ecr.Lines)
	}
	hours, data := ecr.Lines[0], ecr.Lines[1]
	// 3 zones x 0.012 x 730 = 26.28
	if hours.Amount != 26_280_000 || hours.Quantity != 3 || hours.Formula != "3 x $0.012/h x 730 h" || !strings.Contains(hours.Source, "SKUEPH") ||
		!strings.Contains(hours.Note, "per Availability Zone") || !strings.Contains(hours.Note, "did not verify") {
		t.Errorf("hourly line: %+v", hours)
	}
	// 10 GB x 0.01 = 0.10
	if data.Amount != 100_000 || data.Quantity != 10 || data.Basis != model.BasisUsage || data.Window != "last 30 days" ||
		data.Formula != "10 GB at tiered prices from $0.01" || !strings.HasPrefix(data.Note, "Estimate:") {
		t.Errorf("data line: %+v", data)
	}
	if monthly(t, ecr) != 26_380_000 || ecr.Name != "ep-vpce-ecr" || len(ecr.Tags) != 1 || ecr.Type != "Interface" || ecr.Attrs["service"] != ecrSvc {
		t.Errorf("interface endpoint: %+v", ecr)
	}

	s3 := rs[epARN+"vpce-s3"]
	if len(s3.Lines) != 1 || s3.Lines[0].Basis != model.BasisFree || !strings.Contains(s3.Lines[0].Note, "no additional charge") {
		t.Errorf("gateway endpoint: %+v", s3)
	}
	if _, _, ok := s3.Monthly(); ok {
		t.Error("a gateway endpoint has no monthly estimate")
	}

	fw := rs[epARN+"vpce-fw"]
	// 1 zone x 0.012 x 730 = 8.76
	if len(fw.Lines) != 1 || fw.Lines[0].Amount != 8_760_000 || !strings.Contains(fw.Lines[0].Source, "SKUGWLBEH") || !strings.Contains(fw.Lines[0].Note, "not included") {
		t.Errorf("gateway load balancer endpoint: %+v", fw.Lines)
	}

	// Two network interfaces stand in for the missing subnet list: 2 x 0.012 x 730 = 17.52. No datapoints: no data line.
	enis := rs[epARN+"vpce-enis"]
	if len(enis.Lines) != 1 || enis.Lines[0].Amount != 17_520_000 || !strings.Contains(enis.Lines[0].Note, "no data-processing datapoints") || enis.Usage != nil {
		t.Errorf("endpoint counted by network interfaces: %+v", enis)
	}

	for id, want := range map[string]string{
		epARN + "vpce-lattice": "no verified price",
		epARN + "vpce-wait":    "waits for acceptance",
		epARN + "vpce-empty":   "number of billed Availability Zones is unknown",
	} {
		if r := rs[id]; !strings.Contains(r.NotPricedReason, want) || len(r.Lines) != 0 {
			t.Errorf("%s: reason %q, lines %v", id, r.NotPricedReason, r.Lines)
		}
	}

	// One request per priced interface endpoint, for cost, with the four documented dimensions.
	if len(m.requests) != 2 {
		t.Fatalf("%d metric requests, want 2", len(m.requests))
	}
	r0 := m.requests[0]
	if m.classes[0] != cw.ForCost || r0.Namespace != "AWS/PrivateLinkEndpoints" || r0.Metric != "BytesProcessed" || len(r0.Dimensions) != 4 ||
		r0.Dimensions["VPC Endpoint Id"] != "vpce-ecr" || r0.Dimensions["VPC Id"] != "vpc-1" || r0.Dimensions["Endpoint Type"] != "Interface" ||
		r0.Dimensions["Service Name"] != ecrSvc {
		t.Errorf("metric request %+v", r0)
	}
	if strings.Contains(mustJSON(t, got), "hunter2") {
		t.Error("a dropped tag value leaked")
	}
}

func TestEndpointQueries(t *testing.T) {
	q := endpointQuery(testRegion, "PrivateLink", "VpcEndpoint-Hours", "Hrs")
	if q.ServiceCode != "AmazonVPC" || q.Region != testRegion || len(q.Filters) != 2 || q.Filters["productFamily"] != "VpcEndpoint" ||
		q.Filters["endpointType"] != "PrivateLink" || q.Contains["usagetype"] != "VpcEndpoint-Hours" || q.UsageType != "VpcEndpoint-Hours" || q.Unit != "Hrs" {
		t.Errorf("unexpected query %+v", q)
	}
}

// TestEndpointDataTierSharing uses small made-up tiers so the numbers can be checked by hand: the first 100 GB of the
// region cost $0.01, the rest $0.006. Endpoints with 60 GB and 90 GB make 150 GB = 100 x 0.01 + 50 x 0.006 = $1.30,
// shared 60:90 = $0.52 and $0.78.
func TestEndpointDataTierSharing(t *testing.T) {
	const gib = 1 << 30
	pr := stdPrices()
	pr.prices["AmazonVPC/VpcEndpoint-Bytes"] = price.Price{
		USD: 0.01, Unit: "GB", SKU: "SKUEPB", UsageType: "EUC1-VpcEndpoint-Bytes", Published: "2026-11-24",
		Tiers: []price.Tier{{Begin: 0, End: 100, USD: 0.01}, {Begin: 100, Last: true, USD: 0.006}},
	}
	m := &fakeMetrics{points: map[string][]cw.Point{
		epMetric + "Interface," + ecrSvc + ",vpc-1,vpce-a": sums(60 * gib),
		epMetric + "Interface," + ecrSvc + ",vpc-1,vpce-b": sums(40*gib, 50*gib),
	}}
	api := &fakeEndpoints{eps: []ec2types.VpcEndpoint{
		endpoint("vpce-b", ec2types.VpcEndpointTypeInterface, ecrSvc, "subnet-a"),
		endpoint("vpce-a", ec2types.VpcEndpointTypeInterface, ecrSvc, "subnet-a"),
	}}
	got, err := collectEndpoints(context.Background(), newEnv(pr, m).Env, api)
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, got)
	rs := byID(t, got)
	a, b := rs[epARN+"vpce-a"].Lines[1], rs[epARN+"vpce-b"].Lines[1]
	if a.Amount != 520_000 || b.Amount != 780_000 {
		t.Errorf("shares %d and %d, want 520000 and 780000", a.Amount, b.Amount)
	}
	if a.Quantity != 60 || b.Quantity != 90 || !strings.Contains(a.Formula, "60 GB of 150 GB") || !strings.Contains(a.Formula, "$1.30") {
		t.Errorf("shared lines: %+v / %+v", a, b)
	}
	if got[0].ID > got[1].ID {
		t.Error("resources are not sorted by ID")
	}
}

func TestEndpointProblems(t *testing.T) {
	one := func() *fakeEndpoints {
		return &fakeEndpoints{eps: []ec2types.VpcEndpoint{endpoint("vpce-ecr", ec2types.VpcEndpointTypeInterface, ecrSvc, "subnet-a", "subnet-b")}}
	}
	t.Run("missing hourly price", func(t *testing.T) {
		m := &fakeMetrics{}
		got, err := collectEndpoints(context.Background(), newEnv(&fakePricer{}, m).Env, one())
		if err != nil {
			t.Fatal(err)
		}
		checkInvariants(t, got)
		if got[0].NotPricedReason != "No list price found for a VPC endpoint hour (PrivateLink) in eu-central-1." || len(m.requests) != 0 {
			t.Errorf("%+v, %d metric requests", got[0], len(m.requests))
		}
	})
	t.Run("missing data price", func(t *testing.T) {
		pr := stdPrices()
		pr.errs = map[string]error{"AmazonVPC/VpcEndpoint-Bytes": price.ErrAmbiguous}
		m := &fakeMetrics{points: map[string][]cw.Point{epMetric + "Interface," + ecrSvc + ",vpc-1,vpce-ecr": sums(3 << 30)}}
		got, err := collectEndpoints(context.Background(), newEnv(pr, m).Env, one())
		if err != nil {
			t.Fatal(err)
		}
		checkInvariants(t, got)
		// 2 zones x 0.012 x 730 = 17.52, and nothing for the data.
		l := got[0].Lines
		if len(l) != 1 || l[0].Amount != 17_520_000 || !strings.Contains(l[0].Note, "3 GB") || !strings.Contains(l[0].Note, "not priced") {
			t.Errorf("%+v", l)
		}
	})
	t.Run("metrics off", func(t *testing.T) {
		env := newEnv(stdPrices(), &fakeMetrics{err: cw.ErrDisabled})
		got, err := collectEndpoints(context.Background(), env.Env, one())
		if err != nil {
			t.Fatal(err)
		}
		checkInvariants(t, got)
		if len(got[0].Lines) != 1 || !strings.Contains(got[0].Lines[0].Note, "metrics are switched off") || len(*env.gaps) != 0 {
			t.Errorf("%+v, gaps %v", got[0].Lines, *env.gaps)
		}
	})
	t.Run("list denied", func(t *testing.T) {
		got, err := collectEndpoints(context.Background(), newEnv(stdPrices(), nil).Env, &fakeEndpoints{err: apiErr{"UnauthorizedOperation"}})
		if err == nil || got != nil {
			t.Fatalf("got %v, %v", got, err)
		}
	})
}
