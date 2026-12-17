package datac

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/cw"
	"github.com/moveinfra/costmap/internal/model"
)

// fakeS3 implements only the two calls the collector may use; there is no way to list or read objects through it.
type fakeS3 struct {
	buckets   []s3types.Bucket
	locations map[string]s3types.BucketLocationConstraint
	locErr    map[string]error
	listErr   error
	maxAsked  int32
}

func (f *fakeS3) ListBuckets(_ context.Context, in *s3.ListBucketsInput, _ ...func(*s3.Options)) (*s3.ListBucketsOutput, error) {
	f.maxAsked = aws.ToInt32(in.MaxBuckets)
	if f.listErr != nil {
		return nil, f.listErr
	}
	return &s3.ListBucketsOutput{Buckets: f.buckets}, nil
}

func (f *fakeS3) GetBucketLocation(_ context.Context, in *s3.GetBucketLocationInput, _ ...func(*s3.Options)) (*s3.GetBucketLocationOutput, error) {
	name := aws.ToString(in.Bucket)
	if err := f.locErr[name]; err != nil {
		return nil, err
	}
	return &s3.GetBucketLocationOutput{LocationConstraint: f.locations[name]}, nil
}

func bucket(name, region string) s3types.Bucket {
	b := s3types.Bucket{Name: aws.String(name)}
	if region != "" {
		b.BucketRegion = aws.String(region)
	}
	return b
}

func s3Key(region, volumeType string) string {
	return pk("AmazonS3", region, "", "productFamily", "Storage", "volumeType", volumeType)
}

func sizeKey(region, bucket, typ string) string {
	return mk(region, "AWS/S3", "BucketSizeBytes", "BucketName", bucket, "StorageType", typ)
}

func countKey(region, bucket string) string {
	return mk(region, "AWS/S3", "NumberOfObjects", "BucketName", bucket, "StorageType", "AllStorageTypes")
}

// daily returns one daily datapoint of gb GiB dated yesterday 00:00 UTC.
func daily(gb float64) []cw.Point {
	return []cw.Point{{Time: testNow.Truncate(24 * time.Hour).Add(-24 * time.Hour), Average: gb * (1 << 30)}}
}

// standardTiers registers the S3 Standard tiers of eu-central-1 (aws-pricing.md row 60).
func standardTiers(p *fakePricer, key string) {
	p.tiers(key, "GB-Mo", []float64{0, 51200, 512000}, []float64{0.0245, 0.0235, 0.0225})
}

type s3Fixture struct {
	api     *fakeS3
	p       *fakePricer
	m       *fakeMetrics
	listers map[string]*fakeLister
	env     *collect.Env
	gaps    *[]model.Gap
}

func newS3Fixture() *s3Fixture {
	f := &s3Fixture{api: &fakeS3{locations: map[string]s3types.BucketLocationConstraint{}, locErr: map[string]error{}},
		p: newPricer(), m: newMetrics(), listers: map[string]*fakeLister{}}
	f.env, f.gaps = testEnv("global", f.p, f.m)
	return f
}

// size registers a (bucket, storage type) pair with its newest daily size.
func (f *s3Fixture) size(region, bucket, typ string, gb float64) {
	f.lister(region).pairs = append(f.lister(region).pairs, [2]string{bucket, typ})
	f.m.points[sizeKey(region, bucket, typ)] = daily(gb)
}

func (f *s3Fixture) lister(region string) *fakeLister {
	if f.listers[region] == nil {
		f.listers[region] = &fakeLister{}
	}
	return f.listers[region]
}

func (f *s3Fixture) run(t *testing.T) []model.Resource {
	t.Helper()
	rs, err := collectS3(context.Background(), f.env, f.api, func(region string) metricLister { return f.lister(region) })
	if err != nil {
		t.Fatalf("collectS3: %v", err)
	}
	return rs
}

func TestS3TierSharingOnAccountTotal(t *testing.T) {
	f := newS3Fixture()
	f.api.buckets = []s3types.Bucket{bucket("big", "eu-central-1"), bucket("small", "eu-central-1"), bucket("usa", "us-east-1"),
		bucket("empty", "eu-central-1")}
	standardTiers(f.p, s3Key("eu-central-1", "Standard"))
	f.p.tiers(s3Key("us-east-1", "Standard"), "GB-Mo", []float64{0, 51200, 512000}, []float64{0.023, 0.022, 0.021})
	f.p.flat(s3Key("eu-central-1", "Standard - Infrequent Access"), 0.0135, "GB-Mo")
	f.size("eu-central-1", "big", "StandardStorage", 40000)
	f.size("eu-central-1", "small", "StandardStorage", 20000)
	f.size("eu-central-1", "small", "StandardIAStorage", 100)
	f.size("us-east-1", "usa", "StandardStorage", 1000)
	f.m.points[countKey("eu-central-1", "big")] = []cw.Point{{Time: testNow.Add(-30 * time.Hour), Average: 1234567}}

	rs := f.run(t)
	if len(*f.gaps) != 0 || len(rs) != 4 {
		t.Fatalf("resources %d gaps %+v", len(rs), *f.gaps)
	}
	// eu-central-1 Standard total 60,000 GB = 51,200 x 0.0245 + 8,800 x 0.0235 = 1254.40 + 206.80 = 1461.20
	// big holds 2/3 -> 974.133333 ; small holds 1/3 -> 487.066667 ; small also 100 GB Standard-IA x 0.0135 = 1.35
	big, small := find(t, rs, "big"), find(t, rs, "small")
	wantMonthly(t, big, 974_133_333)
	wantMonthly(t, small, 487_066_667+1_350_000)
	bl := line(t, big, "Standard storage")
	if bl.Quantity != 40000 || bl.Unit != "GB-month" || bl.Basis != model.BasisList || bl.UpperBound ||
		!strings.Contains(bl.Formula, "40000 of 60000 GB-month") || !strings.Contains(bl.Formula, "$1461.20") ||
		!strings.Contains(bl.Formula, "0 to 51200 at $0.0245") || !strings.Contains(bl.Note, "requests") ||
		!strings.Contains(bl.Note, "data transfer") || bl.Source == "" {
		t.Errorf("tiered line %+v", bl)
	}
	// effective unit price 1461.20 / 60000
	if d := bl.UnitPrice - 1461.20/60000; d > 1e-12 || d < -1e-12 {
		t.Errorf("unit price %v", bl.UnitPrice)
	}
	if l := line(t, small, "Standard-IA storage"); l.Amount != 1_350_000 || l.Formula != "100 GB-month x $0.0135" ||
		!strings.Contains(l.Note, "Not included: requests") {
		t.Errorf("flat line %+v", l)
	}
	// a single-bucket price computed alone would differ: 40,000 x 0.0245 = 980.00, so the sharing really is on the total
	if big.Lines[0].Amount == 980_000_000 {
		t.Error("tiers were applied per bucket")
	}
	// the other region has its own total: 1000 x 0.023 = 23.00
	wantMonthly(t, find(t, rs, "usa"), 23_000_000)
	wantNotPriced(t, find(t, rs, "empty"), "No size metric yet (new or empty bucket)")

	if big.ID != "arn:aws:s3:::big" || big.Kind != "aws.s3.bucket" || big.Category != model.Storage || big.Region != "eu-central-1" ||
		big.Attrs["size_gb"] != "40000" || big.Attrs["objects"] != "1234567" || big.Attrs["size_measured"] != "2026-11-28" {
		t.Errorf("bucket resource %+v", big)
	}
	if f.api.maxAsked != 1000 {
		t.Errorf("MaxBuckets = %d", f.api.maxAsked)
	}
	if f.lister("eu-central-1").calls != 1 || f.lister("us-east-1").calls != 1 {
		t.Errorf("one ListMetrics per region: %d %d", f.lister("eu-central-1").calls, f.lister("us-east-1").calls)
	}
	c, ok := f.m.call(sizeKey("eu-central-1", "big", "StandardStorage"))
	if !ok || c.class != cw.ForCost || c.req.Period != 24*time.Hour || c.req.Region != "eu-central-1" ||
		!c.req.Start.Equal(time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)) || c.req.Stats[0] != "Average" {
		t.Errorf("size request %+v", c)
	}
	// only pairs that ListMetrics reported are requested: 4 sizes + 3 object counts
	if len(f.m.calls) != 7 {
		t.Errorf("metric requests = %d, want 7", len(f.m.calls))
	}
}

func TestS3ClassesAndUnknownTypes(t *testing.T) {
	f := newS3Fixture()
	f.api.buckets = []s3types.Bucket{bucket("archive", "eu-central-1"), bucket("overheadonly", "eu-central-1"),
		bucket("noprice", "eu-central-1"), bucket("zero", "eu-central-1")}
	f.p.flat(pk("AmazonS3GlacierDeepArchive", "eu-central-1", "", "volumeType", "Glacier Deep Archive"), 0.0018, "GB-Mo")
	// the staging product inside AmazonS3 must never be used for Deep Archive
	f.p.flat(s3Key("eu-central-1", "Glacier Deep Archive"), 0.021, "GB-Mo")
	f.p.flat(s3Key("eu-central-1", "Amazon Glacier"), 0.00405, "GB-Mo")
	f.p.flat(s3Key("eu-central-1", "Intelligent-Tiering Archive Instant Access"), 0.005, "GB-Mo")
	standardTiers(f.p, s3Key("eu-central-1", "Standard"))
	f.size("eu-central-1", "archive", "DeepArchiveStorage", 10000)
	f.size("eu-central-1", "archive", "GlacierStorage", 2000)
	f.size("eu-central-1", "archive", "IntelligentTieringAIAStorage", 400)
	f.size("eu-central-1", "archive", "GlacierObjectOverhead", 3)
	f.size("eu-central-1", "overheadonly", "DeepArchiveStagingStorage", 5)
	f.size("eu-central-1", "noprice", "StandardStorage", 10)
	f.size("eu-central-1", "noprice", "OneZoneIAStorage", 10) // no price registered for One Zone-IA
	f.size("eu-central-1", "zero", "StandardStorage", 0)
	f.size("eu-central-1", "zero", "GlacierStagingStorage", 0) // an empty unmapped type must not blank the bucket

	rs := f.run(t)
	// 10,000 x 0.0018 = 18.00 ; 2,000 x 0.00405 = 8.10 ; 400 x 0.005 = 2.00 ;
	// 3 GB object overhead at the Glacier Flexible Retrieval rate x 0.00405 = 0.01215 ; total 28.11215
	a := find(t, rs, "archive")
	wantMonthly(t, a, 28_112_150)
	if l := line(t, a, "Glacier Deep Archive storage"); l.Amount != 18_000_000 {
		t.Errorf("deep archive line %+v", l)
	}
	if f.p.wasAsked(s3Key("eu-central-1", "Glacier Deep Archive")) {
		t.Error("Deep Archive must be priced from AmazonS3GlacierDeepArchive, not from the AmazonS3 staging product")
	}
	oh := line(t, a, "Glacier Flexible Retrieval object overhead (32 KB per object")
	if oh.Basis != model.BasisList || oh.Amount != 12_150 || oh.Quantity != 3 || oh.Formula != "3 GB-month x $0.00405" ||
		!strings.Contains(oh.Note, "GlacierObjectOverhead") || !strings.Contains(oh.Note, "Glacier Flexible Retrieval storage rate") {
		t.Errorf("overhead line %+v", oh)
	}
	// bytes of a storage type without a price mapping make the bucket not priced, never a lower total
	wantNotPriced(t, find(t, rs, "overheadonly"), "storage type DeepArchiveStagingStorage, for which CostMap has no verified list price mapping")
	// one class without a price makes the whole bucket not priced, instead of a total that is too low
	wantNotPriced(t, find(t, rs, "noprice"), "No list price found for S3 One Zone-IA storage in eu-central-1")
	// a confirmed size of zero is priced at zero, not "no metric"
	z := find(t, rs, "zero")
	wantMonthly(t, z, 0)
	if z.NotPricedReason != "" || z.Attrs["size_gb"] != "0" {
		t.Errorf("zero bucket %+v", z)
	}
	// The empty type is a known zero, not a missing price: a line with basis "none" would make the view call the
	// bucket partly not priced although nothing is missing.
	if l := line(t, z, "Storage type GlacierStagingStorage"); l.Basis != model.BasisFree || l.Amount != 0 || l.Quantity != 0 || l.Formula == "" || l.Source == "" {
		t.Errorf("empty unmapped type line %+v", l)
	}
}

func TestS3OverheadStorageTypes(t *testing.T) {
	f := newS3Fixture()
	f.api.buckets = []s3types.Bucket{bucket("small-objects", "eu-central-1"), bucket("main", "eu-central-1"),
		bucket("vault", "eu-central-1"), bucket("ia-objects", "eu-central-1"), bucket("int-archive", "eu-central-1")}
	standardTiers(f.p, s3Key("eu-central-1", "Standard"))
	f.p.flat(s3Key("eu-central-1", "Standard - Infrequent Access"), 0.0135, "GB-Mo")
	f.p.flat(s3Key("eu-central-1", "One Zone - Infrequent Access"), 0.0108, "GB-Mo")
	f.p.flat(s3Key("eu-central-1", "Glacier Instant Retrieval"), 0.005, "GB-Mo")
	f.p.flat(s3Key("eu-central-1", "Amazon Glacier"), 0.00405, "GB-Mo")
	f.p.flat(pk("AmazonS3GlacierDeepArchive", "eu-central-1", "", "volumeType", "Glacier Deep Archive"), 0.0018, "GB-Mo")
	f.p.flat(s3Key("eu-central-1", "Glacier Deep Archive"), 0.0225, "GB-Mo") // staging product, must not be used
	f.p.flat(s3Key("eu-central-1", "IntelligentTieringArchiveAccess"), 0.00405, "GB-Mo")

	// 10 million 1 KB objects in Standard-IA: about 10 GB of data and 1,200 GB billed to reach 128 KB per object
	f.size("eu-central-1", "small-objects", "StandardIAStorage", 10)
	f.size("eu-central-1", "small-objects", "StandardIASizeOverhead", 1200)
	f.size("eu-central-1", "small-objects", "OneZoneIAStorage", 100)
	f.size("eu-central-1", "small-objects", "OneZoneIASizeOverhead", 50)
	f.size("eu-central-1", "small-objects", "GlacierInstantRetrievalStorage", 1000)
	f.size("eu-central-1", "small-objects", "GlacierIRSizeOverhead", 200)
	// Standard-rate overheads share the Standard tier total with StandardStorage
	f.size("eu-central-1", "main", "StandardStorage", 51000)
	f.size("eu-central-1", "vault", "GlacierStorage", 10000)
	f.size("eu-central-1", "vault", "GlacierObjectOverhead", 320)
	f.size("eu-central-1", "vault", "GlacierS3ObjectOverhead", 300)
	f.size("eu-central-1", "vault", "DeepArchiveStorage", 20000)
	f.size("eu-central-1", "vault", "DeepArchiveObjectOverhead", 400)
	f.size("eu-central-1", "vault", "DeepArchiveS3ObjectOverhead", 100)
	// types whose rate is not verified keep the bucket not priced
	f.size("eu-central-1", "ia-objects", "StandardIAStorage", 500)
	f.size("eu-central-1", "ia-objects", "StandardIAObjectOverhead", 1)
	f.size("eu-central-1", "int-archive", "IntelligentTieringAAStorage", 500)
	f.size("eu-central-1", "int-archive", "IntAAObjectOverhead", 2)

	rs := f.run(t)
	if len(*f.gaps) != 0 {
		t.Fatalf("gaps %+v", *f.gaps)
	}

	// 10 x 0.0135 = 0.135 ; 1,200 x 0.0135 = 16.20 ; 100 x 0.0108 = 1.08 ; 50 x 0.0108 = 0.54 ;
	// 1,000 x 0.005 = 5.00 ; 200 x 0.005 = 1.00 ; total 23.955
	so := find(t, rs, "small-objects")
	wantMonthly(t, so, 23_955_000)
	if l := line(t, so, "Standard-IA minimum object size overhead"); l.Amount != 16_200_000 || l.Quantity != 1200 ||
		l.Formula != "1200 GB-month x $0.0135" || !strings.Contains(l.Note, "StandardIASizeOverhead") ||
		!strings.Contains(l.Note, "Standard-IA storage rate") || !strings.Contains(l.Note, "Not included: requests") {
		t.Errorf("Standard-IA overhead line %+v", l)
	}
	if l := line(t, so, "Standard-IA storage"); l.Amount != 135_000 {
		t.Errorf("Standard-IA line %+v", l)
	}
	if l := line(t, so, "One Zone-IA minimum object size overhead"); l.Amount != 540_000 {
		t.Errorf("One Zone-IA overhead line %+v", l)
	}
	if l := line(t, so, "Glacier Instant Retrieval minimum object size overhead"); l.Amount != 1_000_000 {
		t.Errorf("Glacier IR overhead line %+v", l)
	}

	// Standard product total 51,000 + 300 + 100 = 51,400 GB: 51,200 x 0.0245 + 200 x 0.0235 = 1254.40 + 4.70 = 1259.10
	// main 51,000/51,400 -> 1249.301556 ; 300/51,400 -> 7.348833 ; 100/51,400 -> 2.449611
	// Priced alone, the 400 GB of overhead would start at the first tier again: 400 x 0.0245 = 9.80 instead of 9.798444.
	main, vault := find(t, rs, "main"), find(t, rs, "vault")
	ml := line(t, main, "Standard storage")
	g8 := line(t, vault, "Glacier Flexible Retrieval object overhead (8 KB per object, Standard rate)")
	d8 := line(t, vault, "Glacier Deep Archive object overhead (8 KB per object, Standard rate)")
	if ml.Amount+g8.Amount+d8.Amount != 1_259_100_000 {
		t.Errorf("Standard group shares add up to %d, want 1259100000", ml.Amount+g8.Amount+d8.Amount)
	}
	if ml.Amount != 1_249_301_556 || g8.Amount != 7_348_833 || d8.Amount != 2_449_611 {
		t.Errorf("Standard group shares %d %d %d", ml.Amount, g8.Amount, d8.Amount)
	}
	if !strings.Contains(ml.Formula, "51000 of 51400 GB-month billed at the Standard storage rate") ||
		!strings.Contains(g8.Formula, "300 of 51400 GB-month") || !strings.Contains(g8.Formula, "$1259.10") ||
		!strings.Contains(g8.Note, "GlacierS3ObjectOverhead") || !strings.Contains(g8.Note, "Price tiers apply to the account total") ||
		g8.Basis != model.BasisList || g8.Source == "" {
		t.Errorf("tiered group lines\n%+v\n%+v", ml, g8)
	}
	// vault: 10,000 x 0.00405 = 40.50 ; 320 x 0.00405 = 1.296 ; 20,000 x 0.0018 = 36.00 ; 400 x 0.0018 = 0.72 ;
	// plus its Standard-rate shares 7.348833 + 2.449611 ; total 88.314444
	wantMonthly(t, vault, 40_500_000+1_296_000+36_000_000+720_000+7_348_833+2_449_611)
	if l := line(t, vault, "Glacier Deep Archive object overhead (32 KB per object"); l.Amount != 720_000 ||
		l.Formula != "400 GB-month x $0.0018" {
		t.Errorf("Deep Archive overhead line %+v", l)
	}
	if f.p.wasAsked(s3Key("eu-central-1", "Glacier Deep Archive")) {
		t.Error("Deep Archive overhead must be priced from AmazonS3GlacierDeepArchive, not from the AmazonS3 staging product")
	}

	wantNotPriced(t, find(t, rs, "ia-objects"), "storage type StandardIAObjectOverhead, for which CostMap has no verified list price mapping")
	wantNotPriced(t, find(t, rs, "int-archive"), "storage type IntAAObjectOverhead")
}

func TestS3RegionsFromLocationAndFilter(t *testing.T) {
	f := newS3Fixture()
	f.api.buckets = []s3types.Bucket{bucket("classic", ""), bucket("ireland", ""), bucket("paris", ""), bucket("lost", ""),
		bucket("frankfurt", "eu-central-1")}
	f.api.locations["ireland"] = s3types.BucketLocationConstraintEu
	f.api.locations["paris"] = "eu-west-3"
	f.api.locErr["lost"] = apiErr{"AccessDenied"}
	f.p.flat(s3Key("us-east-1", "Standard"), 0.023, "GB-Mo")
	f.p.flat(s3Key("eu-west-1", "Standard"), 0.023, "GB-Mo")
	f.size("us-east-1", "classic", "StandardStorage", 100)
	f.size("eu-west-1", "ireland", "StandardStorage", 200)

	rs := f.run(t)
	if find(t, rs, "classic").Region != "us-east-1" || find(t, rs, "ireland").Region != "eu-west-1" ||
		find(t, rs, "paris").Region != "eu-west-3" {
		t.Errorf("regions: %s %s %s", find(t, rs, "classic").Region, find(t, rs, "ireland").Region, find(t, rs, "paris").Region)
	}
	wantMonthly(t, find(t, rs, "classic"), 2_300_000) // 100 x 0.023
	wantMonthly(t, find(t, rs, "ireland"), 4_600_000) // 200 x 0.023
	lost := find(t, rs, "lost")
	wantNotPriced(t, lost, "region of this bucket could not be read (AccessDenied)")
	if lost.Region != "global" {
		t.Errorf("unknown region shown as %q", lost.Region)
	}
	wantGap(t, *f.gaps, model.GapDenied, "region of some buckets")

	// with a region limit only buckets of those regions (and the ones whose region is unknown) are listed
	f2 := newS3Fixture()
	f2.api.buckets = []s3types.Bucket{bucket("a", "eu-central-1"), bucket("b", "us-east-1")}
	f2.env.Opt.Regions = []string{"eu-west-1", " US-East-1"} // as typed after a comma
	rs = f2.run(t)
	if len(rs) != 1 || rs[0].Name != "b" || f2.listers["eu-central-1"] != nil {
		t.Errorf("region filter: %+v", rs)
	}
}

func TestS3MetricFailures(t *testing.T) {
	// metrics off: nothing is listed or read, every bucket is not priced with the reason
	f := newS3Fixture()
	f.api.buckets = []s3types.Bucket{bucket("a", "eu-central-1")}
	f.env.Opt.Metrics = "off"
	rs := f.run(t)
	wantNotPriced(t, rs[0], "metrics are switched off")
	if f.listers["eu-central-1"] != nil || len(f.m.calls) != 0 {
		t.Error("metrics off must not call CloudWatch at all")
	}

	// ListMetrics denied: gap, buckets of that region not priced
	f = newS3Fixture()
	f.api.buckets = []s3types.Bucket{bucket("a", "eu-central-1")}
	f.lister("eu-central-1").err = apiErr{"AccessDenied"}
	rs = f.run(t)
	wantNotPriced(t, rs[0], "size metrics of this region could not be listed (AccessDenied)")
	wantGap(t, *f.gaps, model.GapDenied, "size metrics of eu-central-1")

	// one size request runs out of budget: that bucket is not priced, the other one is, with a note on the tiered line
	f = newS3Fixture()
	f.api.buckets = []s3types.Bucket{bucket("ok", "eu-central-1"), bucket("cut", "eu-central-1"), bucket("stale", "eu-central-1")}
	standardTiers(f.p, s3Key("eu-central-1", "Standard"))
	f.size("eu-central-1", "ok", "StandardStorage", 1000)
	f.size("eu-central-1", "cut", "StandardStorage", 500)
	f.size("eu-central-1", "cut", "StandardIAStorage", 500)
	f.m.errs[sizeKey("eu-central-1", "cut", "StandardIAStorage")] = cw.ErrBudget
	f.lister("eu-central-1").pairs = append(f.lister("eu-central-1").pairs, [2]string{"stale", "StandardStorage"}) // listed, no datapoint
	rs = f.run(t)
	wantNotPriced(t, find(t, rs, "cut"), "budget of this scan is used up")
	wantNotPriced(t, find(t, rs, "stale"), "No size datapoint in the last 3 days")
	wantGap(t, *f.gaps, model.GapSkipped, "budget")
	ok := find(t, rs, "ok")
	// the known 500 GB of the cut bucket still count in the total: 1500 x 0.0245 = 36.75, of which 1000/1500 = 24.50
	wantMonthly(t, ok, 24_500_000)
	if l := line(t, ok, "Standard storage"); !strings.Contains(l.Note, "could not be read") {
		t.Errorf("incomplete note missing: %q", l.Note)
	}

	// listing buckets fails: the collector returns the error
	f = newS3Fixture()
	f.api.listErr = apiErr{"AccessDenied"}
	if _, err := collectS3(context.Background(), f.env, f.api, func(string) metricLister { return &fakeLister{} }); err == nil ||
		!strings.Contains(err.Error(), "list S3 buckets") {
		t.Fatalf("err = %v", err)
	}
}

// The CloudWatch StorageType value of S3 Express One Zone is "ExpressOneZoneStorage" (S3 user guide, "Metrics and
// dimensions", read 2026-11-30). The shorter "ExpressOneZone" is not a storage type; bytes reported under an
// unknown type are shown not priced, never priced by guess.
func TestS3ExpressOneZoneStorageTypeKey(t *testing.T) {
	class, component, overhead, known := s3ClassOf("ExpressOneZoneStorage")
	if !known || overhead || class.volumeType != "Express One Zone" || class.service != "AmazonS3" || component != "Express One Zone storage" {
		t.Errorf("ExpressOneZoneStorage: %+v %q overhead=%v known=%v", class, component, overhead, known)
	}
	if _, _, _, known := s3ClassOf("ExpressOneZone"); known {
		t.Error("ExpressOneZone is treated as a storage type")
	}
}
