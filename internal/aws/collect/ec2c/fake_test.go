package ec2c

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/smithy-go"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/cw"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

const (
	testRegion  = "us-east-1"
	testAccount = "123456789012"
)

var testNow = time.Date(2026, 11, 29, 10, 37, 12, 0, time.UTC)

// fakeEC2 serves canned pages. Page i is returned for the i-th call of an operation and gets a NextToken when
// another page follows.
type fakeEC2 struct {
	instances []*ec2.DescribeInstancesOutput
	volumes   []*ec2.DescribeVolumesOutput
	snapshots []*ec2.DescribeSnapshotsOutput
	images    []*ec2.DescribeImagesOutput

	instancesErr, volumesErr, snapshotsErr, imagesErr error

	instanceIn []*ec2.DescribeInstancesInput
	volumeIn   []*ec2.DescribeVolumesInput
	snapshotIn []*ec2.DescribeSnapshotsInput
	imageIn    []*ec2.DescribeImagesInput
}

func token(i, n int) *string {
	if i+1 < n {
		return awssdk.String(fmt.Sprintf("page-%d", i+1))
	}
	return nil
}

func (f *fakeEC2) DescribeInstances(_ context.Context, in *ec2.DescribeInstancesInput, _ ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	i := len(f.instanceIn)
	f.instanceIn = append(f.instanceIn, in)
	if f.instancesErr != nil {
		return nil, f.instancesErr
	}
	if i >= len(f.instances) {
		return &ec2.DescribeInstancesOutput{}, nil
	}
	out := *f.instances[i]
	out.NextToken = token(i, len(f.instances))
	return &out, nil
}

func (f *fakeEC2) DescribeVolumes(_ context.Context, in *ec2.DescribeVolumesInput, _ ...func(*ec2.Options)) (*ec2.DescribeVolumesOutput, error) {
	i := len(f.volumeIn)
	f.volumeIn = append(f.volumeIn, in)
	if f.volumesErr != nil {
		return nil, f.volumesErr
	}
	if i >= len(f.volumes) {
		return &ec2.DescribeVolumesOutput{}, nil
	}
	out := *f.volumes[i]
	out.NextToken = token(i, len(f.volumes))
	return &out, nil
}

func (f *fakeEC2) DescribeSnapshots(_ context.Context, in *ec2.DescribeSnapshotsInput, _ ...func(*ec2.Options)) (*ec2.DescribeSnapshotsOutput, error) {
	i := len(f.snapshotIn)
	f.snapshotIn = append(f.snapshotIn, in)
	if f.snapshotsErr != nil {
		return nil, f.snapshotsErr
	}
	if i >= len(f.snapshots) {
		return &ec2.DescribeSnapshotsOutput{}, nil
	}
	out := *f.snapshots[i]
	out.NextToken = token(i, len(f.snapshots))
	return &out, nil
}

func (f *fakeEC2) DescribeImages(_ context.Context, in *ec2.DescribeImagesInput, _ ...func(*ec2.Options)) (*ec2.DescribeImagesOutput, error) {
	i := len(f.imageIn)
	f.imageIn = append(f.imageIn, in)
	if f.imagesErr != nil {
		return nil, f.imagesErr
	}
	if i >= len(f.images) {
		return &ec2.DescribeImagesOutput{}, nil
	}
	out := *f.images[i]
	out.NextToken = token(i, len(f.images))
	return &out, nil
}

// fakePricer answers from a table keyed by queryKey and records every query.
type fakePricer struct {
	mu     sync.Mutex
	prices map[string]price.Price
	errs   map[string]error
	asked  []string
}

// queryKey is a readable, stable form of a query: every field takes part, so a wrong or extra filter misses.
func queryKey(q price.Query) string {
	var parts []string
	for k, v := range q.Filters {
		parts = append(parts, k+"="+v)
	}
	for k, v := range q.Contains {
		parts = append(parts, k+"~"+v)
	}
	sort.Strings(parts)
	return fmt.Sprintf("%s|%s|%s|ut=%s|unit=%s", q.ServiceCode, q.Region, strings.Join(parts, ";"), q.UsageType, q.Unit)
}

func (f *fakePricer) Lookup(_ context.Context, q price.Query) (price.Price, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := queryKey(q)
	f.asked = append(f.asked, k)
	if err, ok := f.errs[k]; ok {
		return price.Price{}, err
	}
	if p, ok := f.prices[k]; ok {
		return p, nil
	}
	return price.Price{}, price.ErrNoPrice
}

func (f *fakePricer) count(k string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, a := range f.asked {
		if a == k {
			n++
		}
	}
	return n
}

func flatPrice(usd float64, unit, sku, usageType string) price.Price {
	return price.Price{
		USD: usd, Unit: unit, SKU: sku, UsageType: usageType, Published: "2026-11-24", Effective: "2026-11-01",
		Tiers: []price.Tier{{Begin: 0, Last: true, USD: usd}},
	}
}

// Keys of the queries the collectors are expected to send, written out by hand from docs/research/aws-pricing.md
// section 4 so that a change of a filter name or value fails the tests.
func kInstance(itype, op, tenancy string) string {
	return "AmazonEC2|us-east-1|capacitystatus=Used;instanceType=" + itype + ";operation=" + op + ";tenancy=" + tenancy + "|ut=|unit="
}
func kStorage(vt string) string {
	return "AmazonEC2|us-east-1|productFamily=Storage;volumeApiName=" + vt + "|ut=|unit="
}
func kIOPS(vt string) string {
	return "AmazonEC2|us-east-1|productFamily=System Operation;volumeApiName=" + vt + "|ut=|unit=IOPS-Mo"
}
func kIO2(group string) string {
	return "AmazonEC2|us-east-1|group=" + group + ";productFamily=System Operation;volumeApiName=io2|ut=|unit=IOPS-Mo"
}

const (
	kThroughput = "AmazonEC2|us-east-1|productFamily=Provisioned Throughput;volumeApiName=gp3|ut=|unit="
	kSnapStd    = "AmazonEC2|us-east-1|productFamily=Storage Snapshot;usagetype~EBS:SnapshotUsage|ut=EBS:SnapshotUsage|unit="
	kSnapArc    = "AmazonEC2|us-east-1|productFamily=Storage Snapshot;snapshotarchivefeetype=SnapshotArchiveStorage|ut=|unit="
	kEgress     = "AWSDataTransfer||fromRegionCode=us-east-1;transferType=AWS Outbound|ut=|unit="
)

// listPrices returns the us-east-1 list prices recorded in docs/research/aws-pricing.md on 2026-11-29.
func listPrices() *fakePricer {
	return &fakePricer{errs: map[string]error{}, prices: map[string]price.Price{
		kInstance("m5.large", "RunInstances", "Shared"):      flatPrice(0.096, "Hrs", "SKUM5LINUX", "BoxUsage:m5.large"),
		kInstance("m5.large", "RunInstances:0002", "Shared"): flatPrice(0.188, "Hrs", "SKUM5WIN", "BoxUsage:m5.large"),
		kInstance("m5.large", "RunInstances", "Dedicated"):   flatPrice(0.102, "Hrs", "SKUM5DED", "DedicatedUsage:m5.large"),
		kInstance("t4g.small", "RunInstances", "Shared"):     flatPrice(0.0168, "Hrs", "SKUT4G", "BoxUsage:t4g.small"),
		kStorage("gp3"):         flatPrice(0.08, "GB-Mo", "SKUGP3", "EBS:VolumeUsage.gp3"),
		kStorage("gp2"):         flatPrice(0.10, "GB-Mo", "SKUGP2", "EBS:VolumeUsage.gp2"),
		kStorage("io1"):         flatPrice(0.125, "GB-Mo", "SKUIO1", "EBS:VolumeUsage.piops"),
		kStorage("io2"):         flatPrice(0.125, "GB-month", "SKUIO2", "EBS:VolumeUsage.io2"),
		kStorage("st1"):         flatPrice(0.045, "GB-Mo", "SKUST1", "EBS:VolumeUsage.st1"),
		kStorage("sc1"):         flatPrice(0.015, "GB-Mo", "SKUSC1", "EBS:VolumeUsage.sc1"),
		kStorage("standard"):    flatPrice(0.05, "GB-Mo", "SKUSTD", "EBS:VolumeUsage"),
		kIOPS("gp3"):            flatPrice(0.005, "IOPS-Mo", "SKUGP3IOPS", "EBS:VolumeP-IOPS.gp3"),
		kIOPS("io1"):            flatPrice(0.065, "IOPS-Mo", "SKUIO1IOPS", "EBS:VolumeP-IOPS.piops"),
		kIO2("EBS IOPS"):        flatPrice(0.065, "IOPS-Mo", "SKUIO2T1", "EBS:VolumeP-IOPS.io2"),
		kIO2("EBS IOPS Tier 2"): flatPrice(0.0455, "IOPS-Mo", "SKUIO2T2", "EBS:VolumeP-IOPS.io2.tier2"),
		kIO2("EBS IOPS Tier 3"): flatPrice(0.03185, "IOPS-Mo", "SKUIO2T3", "EBS:VolumeP-IOPS.io2.tier3"),
		kThroughput:             flatPrice(40.96, "GiBps-mo", "SKUGP3TP", "EBS:VolumeP-Throughput.gp3"),
		kSnapStd:                flatPrice(0.05, "GB-Mo", "SKUSNAP", "EBS:SnapshotUsage"),
		kSnapArc:                flatPrice(0.0125, "GB-Mo", "SKUSNAPARC", "EBS:SnapshotArchiveStorage"),
		kEgress: {
			USD: 0.09, Unit: "GB", SKU: "SKUEGRESS", UsageType: "DataTransfer-Out-Bytes", Published: "2026-11-24",
			Tiers: []price.Tier{
				{Begin: 0, End: 10240, USD: 0.09}, {Begin: 10240, End: 51200, USD: 0.085},
				{Begin: 51200, End: 153600, USD: 0.07}, {Begin: 153600, Last: true, USD: 0.05},
			},
		},
	}}
}

// fakeMetrics answers per "Metric/InstanceId" (or "Metric/VolumeId") and records every request.
type fakeMetrics struct {
	mu     sync.Mutex
	points map[string][]cw.Point
	errs   map[string]error
	budget int // 0 = unlimited; otherwise requests after this many fail with cw.ErrBudget
	err    error
	reqs   []cw.Request
	class  []cw.Class
}

func (f *fakeMetrics) Get(_ context.Context, class cw.Class, r cw.Request) ([]cw.Point, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		f.reqs = append(f.reqs, r)
		return nil, f.err
	}
	if f.budget > 0 && len(f.reqs) >= f.budget {
		return nil, cw.ErrBudget
	}
	f.reqs = append(f.reqs, r)
	f.class = append(f.class, class)
	id := r.Dimensions["InstanceId"]
	if id == "" {
		id = r.Dimensions["VolumeId"]
	}
	k := r.Metric + "/" + id
	if err, ok := f.errs[k]; ok {
		return nil, err
	}
	return f.points[k], nil
}

func (f *fakeMetrics) Used() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs), f.budget
}

// testEnv wires the fakes into an Env and returns the gaps recorded through it.
func testEnv(t *testing.T, client *fakeEC2, pr price.Pricer, m cw.Metrics) (*collect.Env, *[]model.Gap) {
	t.Helper()
	old := newAPI
	newAPI = func(*collect.Env) api { return client }
	t.Cleanup(func() { newAPI = old })
	var (
		mu   sync.Mutex
		gaps []model.Gap
	)
	e := &collect.Env{
		Region: testRegion, AccountID: testAccount, Partition: "aws",
		Price: pr, Metrics: m,
		Now: func() time.Time { return testNow },
		Gap: func(g model.Gap) {
			mu.Lock()
			defer mu.Unlock()
			gaps = append(gaps, g)
		},
	}
	return e, &gaps
}

// apiError is a minimal AWS API error.
func apiError(code string) error {
	return &smithy.GenericAPIError{Code: code, Message: "User: arn:aws:iam::123456789012:user/example is not authorized"}
}

func byShortID(t *testing.T, rs []model.Resource, id string) model.Resource {
	t.Helper()
	for _, r := range rs {
		if r.ShortID == id {
			return r
		}
	}
	t.Fatalf("resource %s not found", id)
	return model.Resource{}
}

// wantMonthly checks the summed estimate of a resource in micro-dollars.
func wantMonthly(t *testing.T, r model.Resource, want model.Micros) {
	t.Helper()
	got, cur, ok := r.Monthly()
	if !ok {
		t.Fatalf("%s: no monthly estimate (reason %q, lines %+v)", r.ShortID, r.NotPricedReason, r.Lines)
	}
	if got != want || cur != "USD" {
		t.Errorf("%s: monthly = %d %s, want %d USD", r.ShortID, got, cur, want)
	}
}

// wantNotPriced checks rule 2 of the specification: a reason and no list or usage line that could be summed.
func wantNotPriced(t *testing.T, r model.Resource, reasonPart string) {
	t.Helper()
	if r.NotPricedReason == "" || !strings.Contains(r.NotPricedReason, reasonPart) {
		t.Errorf("%s: NotPricedReason = %q, want it to contain %q", r.ShortID, r.NotPricedReason, reasonPart)
	}
	if _, _, ok := r.Monthly(); ok {
		t.Errorf("%s: a not-priced resource has a summed line: %+v", r.ShortID, r.Lines)
	}
	for _, l := range r.Lines {
		if !l.UpperBound {
			t.Errorf("%s: a not-priced resource has line %q", r.ShortID, l.Component)
		}
	}
}

func checkLines(t *testing.T, r model.Resource) {
	t.Helper()
	for _, l := range r.Lines {
		if l.Basis == "" {
			t.Errorf("%s: line %q has no basis", r.ShortID, l.Component)
		}
		if l.Basis == model.BasisList || l.Basis == model.BasisUsage {
			if l.Formula == "" || l.Source == "" || l.Currency != "USD" || l.PriceDate == "" {
				t.Errorf("%s: line %q lacks formula, source, currency or price date: %+v", r.ShortID, l.Component, l)
			}
			if l.Amount <= 0 {
				t.Errorf("%s: line %q has amount %d", r.ShortID, l.Component, l.Amount)
			}
		}
	}
}

var errBoom = errors.New("boom")
