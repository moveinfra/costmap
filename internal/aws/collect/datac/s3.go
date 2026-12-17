package datac

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/cw"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

// s3API is the part of the S3 client the collector uses: the bucket list and bucket locations. Nothing that lists or
// reads objects.
type s3API interface {
	s3.ListBucketsAPIClient
	GetBucketLocation(ctx context.Context, in *s3.GetBucketLocationInput, optFns ...func(*s3.Options)) (*s3.GetBucketLocationOutput, error)
}

// metricLister discovers which metric dimension combinations exist (cloudwatch:ListMetrics). It returns no datapoints.
type metricLister interface {
	cloudwatch.ListMetricsAPIClient
}

func init() {
	collect.Register(collect.Collector{Name: "s3", Global: true, Run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
		return collectS3(ctx, e, s3.NewFromConfig(e.Cfg), func(region string) metricLister {
			cfg := e.Cfg.Copy()
			cfg.Region = region
			return cloudwatch.NewFromConfig(cfg)
		})
	}})
}

const (
	s3NoMetric    = "No size metric yet (new or empty bucket)"
	s3NotIncluded = "requests, retrievals, early deletion, Intelligent-Tiering monitoring, replication and data transfer"
)

// s3Class is the price list product of one CloudWatch StorageType value (aws-pricing.md 5.11).
type s3Class struct {
	service    string
	family     string // productFamily filter, empty when the service code has no such attribute to filter on
	volumeType string
	label      string
}

// s3Classes maps the CloudWatch StorageType dimension to the storage product. The overhead storage types that AWS
// documents with a rate are in s3Overheads. Every other storage type (staging storage, StandardIAObjectOverhead, the
// Intelligent-Tiering archive overheads, anything new) has no verified price mapping: a bucket that holds bytes of
// such a type is shown not priced instead of too low.
var s3Classes = map[string]s3Class{
	"StandardStorage":                {"AmazonS3", "Storage", "Standard", "Standard"},
	"StandardIAStorage":              {"AmazonS3", "Storage", "Standard - Infrequent Access", "Standard-IA"},
	"OneZoneIAStorage":               {"AmazonS3", "Storage", "One Zone - Infrequent Access", "One Zone-IA"},
	"GlacierInstantRetrievalStorage": {"AmazonS3", "Storage", "Glacier Instant Retrieval", "Glacier Instant Retrieval"},
	"GlacierStorage":                 {"AmazonS3", "Storage", "Amazon Glacier", "Glacier Flexible Retrieval"},
	// The Deep Archive price is only in its own service code; inside AmazonS3 the same volumeType is a staging product.
	"DeepArchiveStorage":           {"AmazonS3GlacierDeepArchive", "", "Glacier Deep Archive", "Glacier Deep Archive"},
	"IntelligentTieringFAStorage":  {"AmazonS3", "Storage", "Intelligent-Tiering Frequent Access", "Intelligent-Tiering Frequent Access"},
	"IntelligentTieringIAStorage":  {"AmazonS3", "Storage", "Intelligent-Tiering Infrequent Access", "Intelligent-Tiering Infrequent Access"},
	"IntelligentTieringAIAStorage": {"AmazonS3", "Storage", "Intelligent-Tiering Archive Instant Access", "Intelligent-Tiering Archive Instant Access"},
	"IntelligentTieringAAStorage":  {"AmazonS3", "Storage", "IntelligentTieringArchiveAccess", "Intelligent-Tiering Archive Access"},
	"IntelligentTieringDAAStorage": {"AmazonS3", "Storage", "IntelligentTieringDeepArchiveAccess", "Intelligent-Tiering Deep Archive Access"},
	"ExpressOneZoneStorage":        {"AmazonS3", "Storage", "Express One Zone", "Express One Zone"},
	"ReducedRedundancyStorage":     {"AmazonS3", "Storage", "Reduced Redundancy", "Reduced Redundancy"},
}

// s3Overhead is an overhead storage type that AWS bills at the rate of another storage type.
type s3Overhead struct {
	billedAs  string // key of s3Classes whose product prices these bytes
	component string // line label
}

// s3Overheads lists the overhead storage types whose rate the S3 user guide states
// (https://docs.aws.amazon.com/AmazonS3/latest/userguide/metrics-dimensions.html, read 2026-11-29):
// the "SizeOverhead" types are "the additional bytes charged to meet the minimum object size requirement" of their
// own class; GlacierObjectOverhead and DeepArchiveObjectOverhead are 32 KB per archived object, charged at "S3 Glacier
// Flexible Retrieval rates" and "S3 Glacier Deep Archive rates"; GlacierS3ObjectOverhead and
// DeepArchiveS3ObjectOverhead are 8 KB per archived object, charged at "S3 Standard rates". The Standard-rate types
// are priced together with StandardStorage in one tier total, because they are the same product.
var s3Overheads = map[string]s3Overhead{
	"StandardIASizeOverhead":      {"StandardIAStorage", "Standard-IA minimum object size overhead"},
	"OneZoneIASizeOverhead":       {"OneZoneIAStorage", "One Zone-IA minimum object size overhead"},
	"GlacierIRSizeOverhead":       {"GlacierInstantRetrievalStorage", "Glacier Instant Retrieval minimum object size overhead"},
	"GlacierObjectOverhead":       {"GlacierStorage", "Glacier Flexible Retrieval object overhead (32 KB per object, Glacier Flexible Retrieval rate)"},
	"GlacierS3ObjectOverhead":     {"StandardStorage", "Glacier Flexible Retrieval object overhead (8 KB per object, Standard rate)"},
	"DeepArchiveObjectOverhead":   {"DeepArchiveStorage", "Glacier Deep Archive object overhead (32 KB per object, Glacier Deep Archive rate)"},
	"DeepArchiveS3ObjectOverhead": {"StandardStorage", "Glacier Deep Archive object overhead (8 KB per object, Standard rate)"},
}

// s3ClassOf returns the product that prices a CloudWatch storage type, the label of its line and whether it is an
// overhead type. known is false for a storage type without a verified mapping.
func s3ClassOf(typ string) (class s3Class, component string, overhead, known bool) {
	if c, ok := s3Classes[typ]; ok {
		return c, c.label + " storage", false, true
	}
	if o, ok := s3Overheads[typ]; ok {
		if c, ok := s3Classes[o.billedAs]; ok {
			return c, o.component, true, true
		}
	}
	return s3Class{}, "", false, false
}

// s3Bucket is the working state of one bucket.
type s3Bucket struct {
	name, region string
	created      *time.Time
	arn          string
	reason       string             // not-priced reason found while collecting
	sizes        map[string]float64 // StorageType -> bytes (newest daily average)
	sizeDay      time.Time
	hasPairs     bool // the bucket has size metrics listed
	failed       bool // at least one size request failed
	objects      *float64
}

// collectS3 lists all buckets, reads their size per storage class from the daily CloudWatch storage metrics and
// prices them with the price tiers applied to the account total of each storage class and region.
func collectS3(ctx context.Context, e *collect.Env, api s3API, listerFor func(region string) metricLister) ([]model.Resource, error) {
	s := newScope(e, "s3")

	var buckets []*s3Bucket
	lp := s3.NewListBucketsPaginator(api, &s3.ListBucketsInput{MaxBuckets: aws.Int32(1000)})
	for lp.HasMorePages() {
		page, err := lp.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list S3 buckets: %w", err)
		}
		for _, b := range page.Buckets {
			name := str(b.Name)
			if name == "" {
				continue
			}
			buckets = append(buckets, &s3Bucket{name: name, region: str(b.BucketRegion), created: b.CreationDate,
				arn: collect.ARN(e.Partition, "s3", "", "", name), sizes: map[string]float64{}})
		}
	}

	// Region of each bucket: from the list, else GetBucketLocation.
	parallel(len(buckets), func(i int) {
		b := buckets[i]
		if b.region != "" {
			return
		}
		out, err := api.GetBucketLocation(ctx, &s3.GetBucketLocationInput{Bucket: aws.String(b.name)})
		if err != nil {
			b.reason = "The region of this bucket could not be read (" + errText(err) + ")."
			s.gap(gapStatus(err), "The region of some buckets could not be read ("+errText(err)+"); they are not priced.")
			return
		}
		b.region = locationRegion(out.LocationConstraint)
	})
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("list S3 buckets: %w", err)
	}

	// Honour the region limit of the scan.
	if len(e.Opt.Regions) > 0 {
		keep := map[string]bool{}
		for _, r := range e.Opt.Regions {
			keep[strings.ToLower(strings.TrimSpace(r))] = true // as the other collectors read it
		}
		kept := buckets[:0]
		for _, b := range buckets {
			if b.region == "" || keep[b.region] {
				kept = append(kept, b)
			}
		}
		buckets = kept
	}

	byRegion := map[string][]*s3Bucket{}
	for _, b := range buckets {
		if b.region != "" {
			byRegion[b.region] = append(byRegion[b.region], b)
		}
	}
	regions := make([]string, 0, len(byRegion))
	for r := range byRegion {
		regions = append(regions, r)
	}
	sort.Strings(regions)

	lines := map[*s3Bucket][]model.CostLine{}
	for _, region := range regions {
		s.sizeRegion(ctx, region, byRegion[region], listerFor)
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("read S3 bucket sizes: %w", err)
		}
		s.priceRegion(ctx, region, byRegion[region], lines)
	}

	out := make([]model.Resource, 0, len(buckets))
	for _, b := range buckets {
		r := model.Resource{
			ID: b.arn, Provider: "aws", Category: model.Storage, Kind: "aws.s3.bucket", KindLabel: "S3 buckets",
			Name: b.name, ShortID: b.name, Region: b.region, Created: b.created, Attrs: map[string]string{},
		}
		if r.Region == "" {
			r.Region = "global"
		}
		if b.objects != nil {
			r.Attrs["objects"] = num(*b.objects)
		}
		total := 0.0
		for _, v := range b.sizes {
			total += v
		}
		if len(b.sizes) > 0 {
			r.Attrs["size_gb"] = gbText(total)
			r.Attrs["size_measured"] = b.sizeDay.UTC().Format("2006-01-02")
		}
		switch {
		case b.reason != "":
			r.NotPricedReason = b.reason
		case !hasListLine(lines[b]):
			// only empty storage types without a mapping were reported
			r.NotPricedReason = "CostMap has no verified list price mapping for the storage types of this bucket."
		default:
			r.Lines = lines[b]
		}
		out = append(out, r)
	}
	return out, nil
}

// locationRegion turns a GetBucketLocation answer into a region code: empty means us-east-1, "EU" means eu-west-1.
func locationRegion(lc s3types.BucketLocationConstraint) string {
	switch lc {
	case "":
		return "us-east-1"
	case s3types.BucketLocationConstraintEu:
		return "eu-west-1"
	}
	return string(lc)
}

// sizeRegion fills sizes and object counts of the buckets of one region. It lists the existing (bucket, storage
// type) pairs with ListMetrics instead of guessing storage types, then reads one daily datapoint series per pair.
func (s *scope) sizeRegion(ctx context.Context, region string, buckets []*s3Bucket, listerFor func(string) metricLister) {
	setAll := func(reason string) {
		for _, b := range buckets {
			if b.reason == "" {
				b.reason = reason
			}
		}
	}
	if s.e.Opt.Metrics == "off" || s.e.Metrics == nil {
		setAll(metricReason("bucket size", cw.ErrDisabled))
		return
	}
	byName := map[string]*s3Bucket{}
	for _, b := range buckets {
		byName[b.name] = b
	}

	type pair struct {
		b   *s3Bucket
		typ string
	}
	var pairs []pair
	seen := map[string]bool{}
	lister := listerFor(region)
	mp := cloudwatch.NewListMetricsPaginator(lister, &cloudwatch.ListMetricsInput{
		Namespace: aws.String("AWS/S3"), MetricName: aws.String("BucketSizeBytes"),
	})
	for mp.HasMorePages() {
		page, err := mp.NextPage(ctx)
		if err != nil {
			s.gap(gapStatus(err), "The S3 size metrics of "+region+" could not be listed ("+errText(err)+"); its buckets are not priced.")
			setAll("The size metrics of this region could not be listed (" + errText(err) + ").")
			return
		}
		for _, m := range page.Metrics {
			var name, typ string
			for _, d := range m.Dimensions {
				switch str(d.Name) {
				case "BucketName":
					name = str(d.Value)
				case "StorageType":
					typ = str(d.Value)
				}
			}
			b := byName[name]
			if b == nil || typ == "" || seen[name+"\x00"+typ] {
				continue
			}
			seen[name+"\x00"+typ] = true
			b.hasPairs = true
			pairs = append(pairs, pair{b, typ})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].b.name != pairs[j].b.name {
			return pairs[i].b.name < pairs[j].b.name
		}
		return pairs[i].typ < pairs[j].typ
	})

	// Daily storage metrics carry one point per day at 00:00 UTC; ask for the last three days and take the newest.
	now := s.now()
	start := now.Truncate(24 * time.Hour).Add(-3 * 24 * time.Hour)
	end := now.Truncate(time.Hour)
	if !end.After(start) {
		end = start.Add(24 * time.Hour)
	}
	type result struct {
		pt  cw.Point
		ok  bool
		err error
	}
	results := make([]result, len(pairs))
	parallel(len(pairs), func(i int) {
		pts, err := s.metric(ctx, cw.ForCost, cw.Request{
			Region: region, Namespace: "AWS/S3", Metric: "BucketSizeBytes",
			Dimensions: map[string]string{"BucketName": pairs[i].b.name, "StorageType": pairs[i].typ},
			Stats:      []string{"Average"}, Period: 24 * time.Hour, Start: start, End: end,
		})
		results[i].err = err
		if err == nil {
			results[i].pt, results[i].ok = latest(pts)
		}
	})
	for i, p := range pairs {
		res := results[i]
		switch {
		case res.err != nil:
			p.b.failed = true
			if p.b.reason == "" {
				p.b.reason = metricReason("bucket size", res.err)
			}
		case res.ok:
			p.b.sizes[p.typ] = res.pt.Average
			if res.pt.Time.After(p.b.sizeDay) {
				p.b.sizeDay = res.pt.Time
			}
		}
	}
	for _, b := range buckets {
		switch {
		case b.reason != "":
		case !b.hasPairs:
			b.reason = s3NoMetric + "."
		case len(b.sizes) == 0:
			b.reason = "No size datapoint in the last 3 days (the bucket may have been emptied)."
		}
	}

	// Object counts, only for buckets that have a size.
	var counted []*s3Bucket
	for _, b := range buckets {
		if b.reason == "" {
			counted = append(counted, b)
		}
	}
	parallel(len(counted), func(i int) {
		pts, err := s.metric(ctx, cw.ForCost, cw.Request{
			Region: region, Namespace: "AWS/S3", Metric: "NumberOfObjects",
			Dimensions: map[string]string{"BucketName": counted[i].name, "StorageType": "AllStorageTypes"},
			Stats:      []string{"Average"}, Period: 24 * time.Hour, Start: start, End: end,
		})
		if err != nil {
			return
		}
		if pt, ok := latest(pts); ok {
			v := pt.Average
			counted[i].objects = &v
		}
	})
}

// priceRegion prices the buckets of one region. Storage types that are billed as the same product (a storage class
// and the overhead types charged at its rate) form one group: a product with tiered prices is priced on the account
// total of the group in the region and the cost is shared between the lines by size.
func (s *scope) priceRegion(ctx context.Context, region string, buckets []*s3Bucket, lines map[*s3Bucket][]model.CostLine) {
	incomplete := false
	for _, b := range buckets {
		if b.failed {
			incomplete = true
		}
	}
	// Totals use every size that was read, also of buckets that end up not priced: tiers count all usage.
	types := map[string]bool{}
	for _, b := range buckets {
		for t := range b.sizes {
			types[t] = true
		}
	}
	names := make([]string, 0, len(types))
	for t := range types {
		names = append(names, t)
	}
	sort.Strings(names)

	type entry struct {
		b         *s3Bucket
		typ       string
		component string
		overhead  bool
		gb        float64
	}
	groups := map[s3Class][]entry{}
	var order []s3Class
	for _, typ := range names {
		class, component, overhead, known := s3ClassOf(typ)
		for _, b := range buckets {
			v, ok := b.sizes[typ]
			if !ok {
				continue
			}
			gb := v / bytesPerGB
			switch {
			case known:
				if _, seen := groups[class]; !seen {
					order = append(order, class)
				}
				groups[class] = append(groups[class], entry{b, typ, component, overhead, gb})
			case gb > 0:
				// Billed bytes without a price: show the bucket not priced instead of too low.
				if b.reason == "" {
					b.reason = "This bucket holds data of the storage type " + typ + ", for which CostMap has no verified list " +
						"price mapping; it is not priced instead of shown too low."
				}
			default:
				// Zero bytes cost nothing at any price, so nothing is missing from the estimate. The line is a
				// known zero (basis "free"), not basis "none": a "none" line would mark the bucket as partly not
				// priced.
				lines[b] = append(lines[b], model.CostLine{
					Component: "Storage type " + typ, Quantity: 0, Unit: "GB-month", Currency: "USD", Basis: model.BasisFree,
					Formula: "0 GB-month", Source: "CloudWatch BucketSizeBytes",
					Note: "Empty (0 bytes), so nothing is charged. CostMap has no verified list price mapping for the storage type " + typ + ".",
				})
			}
		}
	}

	for _, class := range order {
		entries := groups[class]
		f := map[string]string{"volumeType": class.volumeType}
		if class.family != "" {
			f["productFamily"] = class.family
		}
		p, reason := s.lookup(ctx, price.Query{ServiceCode: class.service, Region: region, Filters: f}, unitGBMonth,
			"S3 "+class.label+" storage in "+region)
		if reason != "" {
			// One class without a price makes the bucket incomplete: show it not priced instead of too low.
			for _, e := range entries {
				if e.b.reason == "" {
					e.b.reason = reason
				}
			}
			continue
		}
		note := func(e entry) string {
			if e.overhead {
				return "CloudWatch reports these bytes as the storage type " + e.typ + "; AWS bills them at the " +
					class.label + " storage rate. " + notIncluded(s3NotIncluded)
			}
			return notIncluded(s3NotIncluded)
		}
		if !tiered(p) {
			for _, e := range entries {
				l := collect.MonthlyLine(e.component, e.gb, "GB-month", p)
				l.Note = note(e)
				lines[e.b] = append(lines[e.b], l)
			}
			continue
		}
		gbs := make([]float64, len(entries))
		for i, e := range entries {
			gbs[i] = e.gb
		}
		shares, total, cost := share(p, gbs)
		for i, e := range entries {
			l := model.CostLine{
				Component: e.component, Quantity: e.gb, Unit: "GB-month", UnitPrice: p.USD,
				Amount: shares[i], Currency: "USD", Basis: model.BasisList, Source: p.Source(), PriceDate: p.Published,
				Formula: fmt.Sprintf("%s of %s GB-month billed at the %s storage rate in the account and region; the total costs %s at tiered prices (%s) and is shared by size",
					num(e.gb), num(total), class.label, usd(cost.Float()), tiersText(p)),
				Note: "Price tiers apply to the account total, not to one bucket. " + note(e),
			}
			if total > 0 {
				l.UnitPrice = cost.Float() / total
			}
			if incomplete {
				l.Note += " Some bucket sizes of this region could not be read, so the tier split may be slightly off."
			}
			lines[e.b] = append(lines[e.b], l)
		}
	}
}

// hasListLine reports whether at least one line carries a list price.
func hasListLine(lines []model.CostLine) bool {
	for _, l := range lines {
		if l.Basis == model.BasisList {
			return true
		}
	}
	return false
}
