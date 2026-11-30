package datac

import (
	"context"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	ddbtypes "github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/moveinfra/costmap/internal/model"
)

// fakeDynamo implements ListTables and DescribeTable only: no Scan, Query or GetItem exists on it.
type fakeDynamo struct {
	tables  map[string]*ddbtypes.TableDescription
	order   []string
	errs    map[string]error
	listErr error
}

func (f *fakeDynamo) ListTables(context.Context, *dynamodb.ListTablesInput, ...func(*dynamodb.Options)) (*dynamodb.ListTablesOutput, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return &dynamodb.ListTablesOutput{TableNames: f.order}, nil
}

func (f *fakeDynamo) DescribeTable(_ context.Context, in *dynamodb.DescribeTableInput, _ ...func(*dynamodb.Options)) (*dynamodb.DescribeTableOutput, error) {
	name := aws.ToString(in.TableName)
	if err := f.errs[name]; err != nil {
		return nil, err
	}
	return &dynamodb.DescribeTableOutput{Table: f.tables[name]}, nil
}

func (f *fakeDynamo) add(d *ddbtypes.TableDescription) {
	if f.tables == nil {
		f.tables = map[string]*ddbtypes.TableDescription{}
	}
	f.tables[aws.ToString(d.TableName)] = d
	f.order = append(f.order, aws.ToString(d.TableName))
}

func throughput(r, w int64) *ddbtypes.ProvisionedThroughputDescription {
	return &ddbtypes.ProvisionedThroughputDescription{ReadCapacityUnits: aws.Int64(r), WriteCapacityUnits: aws.Int64(w)}
}

func table(name string, rcu, wcu int64, gb float64) *ddbtypes.TableDescription {
	return &ddbtypes.TableDescription{TableName: aws.String(name),
		TableArn:    aws.String("arn:aws:dynamodb:us-east-1:123456789012:table/" + name),
		TableStatus: ddbtypes.TableStatusActive, ProvisionedThroughput: throughput(rcu, wcu),
		TableSizeBytes: aws.Int64(int64(gb * (1 << 30))), ItemCount: aws.Int64(42)}
}

func onDemand(name string, gb float64) *ddbtypes.TableDescription {
	d := table(name, 0, 0, gb)
	d.BillingModeSummary = &ddbtypes.BillingModeSummary{BillingMode: ddbtypes.BillingModePayPerRequest}
	return d
}

func ddbKey(region, family, attr, value string) string {
	return pk("AmazonDynamoDB", region, "", "productFamily", family, attr, value)
}

// ddbPrices registers the us-east-1 prices of aws-pricing.md 5.15.
func ddbPrices(p *fakePricer) {
	p.tiers(ddbKey("us-east-1", "Provisioned IOPS", "group", "DDB-ReadUnits"), "ReadCapacityUnit-Hrs", []float64{0, 18600}, []float64{0, 0.00013})
	p.tiers(ddbKey("us-east-1", "Provisioned IOPS", "group", "DDB-WriteUnits"), "WriteCapacityUnit-Hrs", []float64{0, 18600}, []float64{0, 0.00065})
	p.tiers(ddbKey("us-east-1", "Database Storage", "volumeType", "Amazon DynamoDB - Indexed DataStore"), "GB-Mo", []float64{0, 25}, []float64{0, 0.25})
}

func TestDynamoDBProvisionedSharedFreeTier(t *testing.T) {
	p := newPricer()
	ddbPrices(p)
	api := &fakeDynamo{}
	a := table("a", 30, 10, 28)
	// a global secondary index adds 10 RCU, 10 WCU and 2 GB; a local one adds 0.5 GB
	a.GlobalSecondaryIndexes = []ddbtypes.GlobalSecondaryIndexDescription{{IndexName: aws.String("g"),
		ProvisionedThroughput: throughput(10, 10), IndexSizeBytes: aws.Int64(2 << 30)}}
	a.LocalSecondaryIndexes = []ddbtypes.LocalSecondaryIndexDescription{{IndexName: aws.String("l"), IndexSizeBytes: aws.Int64(1 << 29)}}
	api.add(a)
	api.add(table("b", 10, 60, 9.5))
	api.add(onDemand("c", 10))
	e, gaps := testEnv("us-east-1", p, newMetrics())
	rs, err := collectDynamoDB(context.Background(), e, api)
	if err != nil || len(*gaps) != 0 || len(rs) != 3 {
		t.Fatalf("err %v gaps %+v n %d", err, *gaps, len(rs))
	}
	ra, rb, rc := find(t, rs, "a"), find(t, rs, "b"), find(t, rs, "c")

	// read: a 40 RCU, b 10 RCU -> 50 x 730 = 36,500 RCU-hours ; (36,500 - 18,600) x 0.00013 = 2.327
	//   a 4/5 = 1.8616 ; b 1/5 = 0.4654
	if l := line(t, ra, "Read capacity"); l.Amount != 1_861_600 || l.Quantity != 40 || l.Hours != 730 ||
		!strings.Contains(l.Formula, "29200 of 36500 RCU-hours") || !strings.Contains(l.Note, "always-free allowance") {
		t.Errorf("a read %+v", l)
	}
	if l := line(t, rb, "Read capacity"); l.Amount != 465_400 {
		t.Errorf("b read %+v", l)
	}
	// write: a 20 WCU, b 60 WCU -> 80 x 730 = 58,400 WCU-hours ; (58,400 - 18,600) x 0.00065 = 25.87
	//   a 1/4 = 6.4675 ; b 3/4 = 19.4025
	if l := line(t, ra, "Write capacity"); l.Amount != 6_467_500 {
		t.Errorf("a write %+v", l)
	}
	if l := line(t, rb, "Write capacity"); l.Amount != 19_402_500 {
		t.Errorf("b write %+v", l)
	}
	// storage: a 28 + 2 + 0.5 = 30.5 GB, b 9.5 GB, on-demand c 10 GB -> 50 GB ; (50 - 25) x 0.25 = 6.25
	//   a 30.5/50 = 3.8125 ; b 9.5/50 = 1.1875 ; c's 1.25 is not shown because c is not priced
	if l := line(t, ra, "Storage"); l.Amount != 3_812_500 || l.Quantity != 30.5 || !strings.Contains(l.Formula, "30.5 of 50 GB-month") {
		t.Errorf("a storage %+v", l)
	}
	if l := line(t, rb, "Storage"); l.Amount != 1_187_500 {
		t.Errorf("b storage %+v", l)
	}
	wantMonthly(t, ra, 1_861_600+6_467_500+3_812_500)
	wantMonthly(t, rb, 465_400+19_402_500+1_187_500)
	wantNotPriced(t, rc, "Usage-based (on-demand capacity)")
	if rc.Attrs["billing_mode"] != "on-demand" || rc.Attrs["size_gb"] != "10" || rc.Type != "on-demand, Standard" {
		t.Errorf("on-demand table %+v", rc)
	}
	if ra.ID != "arn:aws:dynamodb:us-east-1:123456789012:table/a" || ra.Kind != "aws.dynamodb.table" || ra.Category != model.Databases ||
		ra.State != "ACTIVE" || ra.Attrs["read_capacity_units"] != "40" || ra.Attrs["items"] != "42" {
		t.Errorf("table resource %+v", ra)
	}
}

func TestDynamoDBInsideFreeTierAndIAClass(t *testing.T) {
	p := newPricer()
	ddbPrices(p)
	// Standard-IA class: flat illustrative capacity prices, storage 0.10 per GB-month (aws-pricing.md 5.15)
	p.flat(ddbKey("us-east-1", "Provisioned IOPS", "group", "DDB-ReadUnitsIA"), 0.00016, "ReadCapacityUnit-Hrs")
	p.flat(ddbKey("us-east-1", "Provisioned IOPS", "group", "DDB-WriteUnitsIA"), 0.0008, "WriteCapacityUnit-Hrs")
	p.flat(ddbKey("us-east-1", "Database Storage", "volumeType", "Amazon DynamoDB - Indexed DataStore - IA"), 0.10, "GB-Mo")
	api := &fakeDynamo{}
	api.add(table("tiny", 5, 5, 1)) // 5 x 730 = 3,650 unit-hours and 1 GB: all inside the free tiers
	ia := table("cold", 10, 2, 200)
	ia.TableClassSummary = &ddbtypes.TableClassSummary{TableClass: ddbtypes.TableClassStandardInfrequentAccess}
	api.add(ia)
	odd := table("odd", 1, 1, 1)
	odd.TableClassSummary = &ddbtypes.TableClassSummary{TableClass: "FUTURE_CLASS"}
	api.add(odd)
	noThroughput := table("nothroughput", 1, 1, 1)
	noThroughput.ProvisionedThroughput = nil
	api.add(noThroughput)
	e, _ := testEnv("us-east-1", p, newMetrics())
	rs, err := collectDynamoDB(context.Background(), e, api)
	if err != nil {
		t.Fatal(err)
	}
	tiny := find(t, rs, "tiny")
	wantMonthly(t, tiny, 0) // a real $0 from the price list's free tier, shown as a list price, not as "not priced"
	if len(tiny.Lines) != 3 || tiny.NotPricedReason != "" {
		t.Errorf("tiny %+v", tiny)
	}
	// IA: 10 x 0.00016 x 730 = 1.168 ; 2 x 0.0008 x 730 = 1.168 ; 200 x 0.10 = 20.00 ; total 22.336
	cold := find(t, rs, "cold")
	wantMonthly(t, cold, 22_336_000)
	if l := line(t, cold, "Read capacity"); l.Formula != "10 x $0.00016/h x 730 h" {
		t.Errorf("flat capacity formula %q", l.Formula)
	}
	wantNotPriced(t, find(t, rs, "odd"), "table class \"FUTURE_CLASS\"")
	wantNotPriced(t, find(t, rs, "nothroughput"), "did not report the provisioned capacity")
}

func TestDynamoDBFailures(t *testing.T) {
	p := newPricer() // no prices at all
	api := &fakeDynamo{errs: map[string]error{"denied": apiErr{"AccessDeniedException"}}}
	api.add(table("t", 5, 5, 1))
	api.order = append(api.order, "denied")
	e, gaps := testEnv("us-east-1", p, newMetrics())
	rs, err := collectDynamoDB(context.Background(), e, api)
	if err != nil {
		t.Fatal(err)
	}
	wantNotPriced(t, find(t, rs, "t"), "No list price found for DynamoDB Standard read capacity")
	d := find(t, rs, "denied")
	wantNotPriced(t, d, "table details could not be read (AccessDeniedException)")
	if d.ID != "arn:aws:dynamodb:us-east-1:123456789012:table/denied" {
		t.Errorf("fallback ARN %q", d.ID)
	}
	wantGap(t, *gaps, model.GapDenied, "could not be described")

	if _, err := collectDynamoDB(context.Background(), e, &fakeDynamo{listErr: apiErr{"AccessDeniedException"}}); err == nil ||
		!strings.Contains(err.Error(), "list DynamoDB tables") {
		t.Fatalf("err = %v", err)
	}
}
