package datac

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	ddbtypes "github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

// dynamoAPI is the part of the DynamoDB client the collector uses. Never Scan or Query: they read customer data.
type dynamoAPI interface {
	dynamodb.ListTablesAPIClient
	DescribeTable(ctx context.Context, in *dynamodb.DescribeTableInput, optFns ...func(*dynamodb.Options)) (*dynamodb.DescribeTableOutput, error)
}

func init() {
	collect.Register(collect.Collector{Name: "dynamodb", Run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
		return collectDynamoDB(ctx, e, dynamodb.NewFromConfig(e.Cfg))
	}})
}

const (
	ddbService     = "AmazonDynamoDB"
	ddbNotIncluded = "backups, point-in-time recovery, streams, global table replication and data transfer"
	ddbFreeNote    = "A $0 first tier is the always-free allowance in the price list; it is applied once to the account total of the region."
)

// ddbClass is the set of price list products of one table class (aws-pricing.md 5.15).
type ddbClass struct {
	label, readGroup, writeGroup, storageVolume string
}

var ddbClasses = map[ddbtypes.TableClass]ddbClass{
	ddbtypes.TableClassStandard: {"Standard", "DDB-ReadUnits", "DDB-WriteUnits", "Amazon DynamoDB - Indexed DataStore"},
	ddbtypes.TableClassStandardInfrequentAccess: {"Standard-IA", "DDB-ReadUnitsIA", "DDB-WriteUnitsIA",
		"Amazon DynamoDB - Indexed DataStore - IA"},
}

// ddbTable is the working state of one table.
type ddbTable struct {
	res         model.Resource
	class       ddbtypes.TableClass
	provisioned bool
	rcu, wcu    float64 // table plus global secondary indexes
	gb          float64 // table plus indexes
	known       bool    // DescribeTable succeeded and the class is known
	reason      string
	lines       []model.CostLine
}

// collectDynamoDB lists the tables of one region. Provisioned capacity and storage are priced; on-demand tables are
// listed as usage-based. Prices with a free first tier are computed on the account total and shared between tables.
func collectDynamoDB(ctx context.Context, e *collect.Env, api dynamoAPI) ([]model.Resource, error) {
	s := newScope(e, "dynamodb")

	var names []string
	lp := dynamodb.NewListTablesPaginator(api, &dynamodb.ListTablesInput{})
	for lp.HasMorePages() {
		page, err := lp.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list DynamoDB tables: %w", err)
		}
		names = append(names, page.TableNames...)
	}

	tables := make([]*ddbTable, len(names))
	parallel(len(names), func(i int) {
		tables[i] = s.describeTable(ctx, api, names[i])
	})
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("describe DynamoDB tables: %w", err)
	}

	for class, products := range ddbClasses {
		var members []*ddbTable
		for _, t := range tables {
			if t.known && t.class == class {
				members = append(members, t)
			}
		}
		if len(members) > 0 {
			s.priceTables(ctx, products, members)
		}
	}

	out := make([]model.Resource, 0, len(tables))
	for _, t := range tables {
		if t.reason != "" {
			t.res.NotPricedReason = t.reason
		} else {
			t.res.Lines = t.lines
		}
		out = append(out, t.res)
	}
	return out, nil
}

func (s *scope) describeTable(ctx context.Context, api dynamoAPI, name string) *ddbTable {
	t := &ddbTable{res: model.Resource{
		ID:       collect.ARN(s.e.Partition, "dynamodb", s.e.Region, s.e.AccountID, "table/"+name),
		Provider: "aws", Category: model.Databases, Kind: "aws.dynamodb.table", KindLabel: "DynamoDB tables",
		Name: name, ShortID: name, Region: s.e.Region, Attrs: map[string]string{},
	}}
	out, err := api.DescribeTable(ctx, &dynamodb.DescribeTableInput{TableName: aws.String(name)})
	if err != nil || out == nil || out.Table == nil {
		text := "no details returned"
		status := model.GapError
		if err != nil {
			text, status = errText(err), gapStatus(err)
		}
		s.gap(status, "Some DynamoDB tables could not be described ("+text+"); they are not priced and are missing from the account totals used for price tiers.")
		t.reason = "The table details could not be read (" + text + ")."
		return t
	}
	d := out.Table
	if arn := str(d.TableArn); arn != "" {
		t.res.ID = arn
	}
	t.res.State = string(d.TableStatus)
	t.res.Created = d.CreationDateTime

	t.class = ddbtypes.TableClassStandard
	if d.TableClassSummary != nil && d.TableClassSummary.TableClass != "" {
		t.class = d.TableClassSummary.TableClass
	}
	t.provisioned = d.BillingModeSummary == nil || d.BillingModeSummary.BillingMode != ddbtypes.BillingModePayPerRequest

	bytes := float64(i64(d.TableSizeBytes))
	throughputOK := d.ProvisionedThroughput != nil
	if d.ProvisionedThroughput != nil {
		t.rcu = float64(i64(d.ProvisionedThroughput.ReadCapacityUnits))
		t.wcu = float64(i64(d.ProvisionedThroughput.WriteCapacityUnits))
	}
	for _, g := range d.GlobalSecondaryIndexes {
		bytes += float64(i64(g.IndexSizeBytes))
		if g.ProvisionedThroughput != nil {
			t.rcu += float64(i64(g.ProvisionedThroughput.ReadCapacityUnits))
			t.wcu += float64(i64(g.ProvisionedThroughput.WriteCapacityUnits))
		} else {
			throughputOK = false
		}
	}
	for _, l := range d.LocalSecondaryIndexes {
		bytes += float64(i64(l.IndexSizeBytes))
	}
	t.gb = bytes / bytesPerGB

	a := t.res.Attrs
	a["table_class"] = string(t.class)
	a["size_gb"] = num(t.gb)
	if d.ItemCount != nil {
		a["items"] = itoa(*d.ItemCount)
	}
	a["global_secondary_indexes"] = itoa(int64(len(d.GlobalSecondaryIndexes)))
	if n := len(d.Replicas); n > 0 {
		a["replicas"] = itoa(int64(n))
	}

	products, classKnown := ddbClasses[t.class]
	t.known = classKnown
	switch {
	case !classKnown:
		t.reason = fmt.Sprintf("No list price mapping for table class %q.", string(t.class))
	case !t.provisioned:
		t.res.Type = "on-demand, " + products.label
		a["billing_mode"] = "on-demand"
		t.rcu, t.wcu = 0, 0
		t.reason = "Usage-based (on-demand capacity); CostMap does not price it yet."
	default:
		t.res.Type = "provisioned, " + products.label
		a["billing_mode"] = "provisioned"
		a["read_capacity_units"] = num(t.rcu)
		a["write_capacity_units"] = num(t.wcu)
		if !throughputOK {
			t.rcu, t.wcu = 0, 0
			t.reason = "The API did not report the provisioned capacity of the table or of one of its indexes."
		}
	}
	return t
}

// priceTables prices the tables of one table class. Every table of the class counts in the totals; only provisioned
// tables without a reason get lines.
func (s *scope) priceTables(ctx context.Context, c ddbClass, tables []*ddbTable) {
	var priced []*ddbTable
	for _, t := range tables {
		if t.reason == "" {
			priced = append(priced, t)
		}
	}
	if len(priced) == 0 {
		return
	}
	fail := func(reason string) {
		for _, t := range priced {
			t.reason = reason
		}
	}
	rp, reason := s.lookup(ctx, price.Query{ServiceCode: ddbService, Filters: map[string]string{
		"productFamily": "Provisioned IOPS", "group": c.readGroup}}, unitRCUHour, "DynamoDB "+c.label+" read capacity")
	if reason != "" {
		fail(reason)
		return
	}
	wp, reason := s.lookup(ctx, price.Query{ServiceCode: ddbService, Filters: map[string]string{
		"productFamily": "Provisioned IOPS", "group": c.writeGroup}}, unitWCUHour, "DynamoDB "+c.label+" write capacity")
	if reason != "" {
		fail(reason)
		return
	}
	sp, reason := s.lookup(ctx, price.Query{ServiceCode: ddbService, Filters: map[string]string{
		"productFamily": "Database Storage", "volumeType": c.storageVolume}}, unitGBMonth, "DynamoDB "+c.label+" storage")
	if reason != "" {
		fail(reason)
		return
	}

	capacity := func(component, unit string, p price.Price, get func(*ddbTable) float64) {
		if !tiered(p) {
			for _, t := range priced {
				l := collect.HourlyLine(component, get(t), unit, p)
				l.Note = "Table plus its global secondary indexes."
				t.lines = append(t.lines, l)
			}
			return
		}
		hours := make([]float64, len(tables))
		for i, t := range tables {
			hours[i] = get(t) * price.HoursPerMonth
		}
		shares, total, cost := share(p, hours)
		for i, t := range tables {
			if t.reason != "" {
				continue
			}
			l := model.CostLine{
				Component: component, Quantity: get(t), Unit: unit, UnitPrice: p.USD, Hours: price.HoursPerMonth,
				Amount: shares[i], Currency: "USD", Basis: model.BasisList, Source: p.Source(), PriceDate: p.Published,
				Formula: fmt.Sprintf("%s %s x %s h = %s of %s %s-hours provisioned in the account and region; the total costs %s at tiered prices (%s) and is shared by capacity",
					num(get(t)), unit, num(price.HoursPerMonth), num(hours[i]), num(total), unit, usd(cost.Float()), tiersText(p)),
				Note: "Table plus its global secondary indexes. " + ddbFreeNote,
			}
			if total > 0 {
				l.UnitPrice = cost.Float() / total
			}
			t.lines = append(t.lines, l)
		}
	}
	capacity("Read capacity", "RCU", rp, func(t *ddbTable) float64 { return t.rcu })
	capacity("Write capacity", "WCU", wp, func(t *ddbTable) float64 { return t.wcu })

	if !tiered(sp) {
		for _, t := range priced {
			l := collect.MonthlyLine("Storage", t.gb, "GB-month", sp)
			l.Note = "Table size plus index sizes, as reported by the API (updated about every six hours). " + notIncluded(ddbNotIncluded)
			t.lines = append(t.lines, l)
		}
		return
	}
	gbs := make([]float64, len(tables))
	for i, t := range tables {
		gbs[i] = t.gb
	}
	shares, total, cost := share(sp, gbs)
	for i, t := range tables {
		if t.reason != "" {
			continue
		}
		l := model.CostLine{
			Component: "Storage", Quantity: t.gb, Unit: "GB-month", UnitPrice: sp.USD,
			Amount: shares[i], Currency: "USD", Basis: model.BasisList, Source: sp.Source(), PriceDate: sp.Published,
			Formula: fmt.Sprintf("%s of %s GB-month stored in tables of this class in the account and region; the total costs %s at tiered prices (%s) and is shared by size",
				num(t.gb), num(total), usd(cost.Float()), tiersText(sp)),
			Note: "Table size plus index sizes, as reported by the API (updated about every six hours). " + ddbFreeNote + " " + notIncluded(ddbNotIncluded),
		}
		if total > 0 {
			l.UnitPrice = cost.Float() / total
		}
		t.lines = append(t.lines, l)
	}
}
