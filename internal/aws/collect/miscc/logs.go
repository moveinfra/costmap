package miscc

import (
	"context"
	"fmt"
	"strings"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	logstypes "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

// logsAPI is the part of the CloudWatch Logs client this collector uses.
type logsAPI interface {
	cloudwatchlogs.DescribeLogGroupsAPIClient
}

var newLogs = func(cfg awssdk.Config) logsAPI { return cloudwatchlogs.NewFromConfig(cfg) }

func init() {
	collect.Register(collect.Collector{
		Name: "logs",
		Run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
			return runLogs(ctx, e, newLogs(e.Cfg))
		},
	})
}

const bytesPerGB = 1 << 30

const logStorageNote = "Up to this amount: AWS bills compressed bytes and CostMap could not verify whether the stored " +
	"size it reads is compressed. Ingestion, usually the larger part of the CloudWatch Logs cost, is not included."

// logStorageQuery is the verified filter set 94 of aws-pricing.md.
func logStorageQuery(region string) price.Query {
	return price.Query{
		ServiceCode: "AmazonCloudWatch", Region: region,
		Filters:   map[string]string{"productFamily": "Storage Snapshot"},
		UsageType: "TimedStorage-ByteHrs",
	}
}

// runLogs lists the log groups of one region and prices their stored bytes as an upper bound.
func runLogs(ctx context.Context, e *collect.Env, api logsAPI) ([]model.Resource, error) {
	var out []model.Resource
	var storage priceResult
	p := cloudwatchlogs.NewDescribeLogGroupsPaginator(api, &cloudwatchlogs.DescribeLogGroupsInput{Limit: awssdk.Int32(50)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("describe log groups: %w", err)
		}
		for i := range page.LogGroups {
			g := &page.LogGroups[i]
			r, ok := logGroupResource(e, g)
			if !ok {
				continue
			}
			class := g.LogGroupClass
			switch {
			case class != "" && class != logstypes.LogGroupClassStandard:
				r.NotPricedReason = fmt.Sprintf("Log class %s: CostMap has no verified storage price for this class.", class)
			case g.StoredBytes == nil || *g.StoredBytes < 0:
				r.NotPricedReason = "AWS did not report the stored size of this log group."
			default:
				pr, err := storage.get(ctx, e, logStorageQuery(e.Region), unitsGBMonth)
				if err != nil {
					r.NotPricedReason = collect.NotPriced("CloudWatch Logs storage", err)
					break
				}
				line := collect.MonthlyLine("Log storage", float64(*g.StoredBytes)/bytesPerGB, "GB-month", pr)
				line.UpperBound = true
				line.Note = logStorageNote
				r.Lines = []model.CostLine{line}
			}
			out = append(out, r)
		}
	}
	return out, nil
}

func logGroupResource(e *collect.Env, g *logstypes.LogGroup) (model.Resource, bool) {
	name := str(g.LogGroupName)
	id := str(g.LogGroupArn)
	if id == "" {
		id = strings.TrimSuffix(str(g.Arn), ":*")
	}
	if id == "" {
		if name == "" {
			return model.Resource{}, false
		}
		id = collect.ARN(e.Partition, "logs", e.Region, e.AccountID, "log-group:"+name)
	}
	attrs := map[string]string{}
	if g.StoredBytes != nil {
		attrs["stored_bytes"] = itoa(*g.StoredBytes)
	}
	if g.RetentionInDays != nil {
		attrs["retention_days"] = itoa(int64(*g.RetentionInDays))
	} else {
		attrs["retention_days"] = "never expires"
	}
	class := string(g.LogGroupClass)
	setAttr(attrs, "log_class", class)
	r := model.Resource{
		ID: id, Provider: providerID, Category: model.Other,
		Kind: "aws.logs.group", KindLabel: "CloudWatch log groups",
		Name: name, Region: e.Region, Type: class, Attrs: attrs,
	}
	if g.CreationTime != nil && *g.CreationTime > 0 {
		t := time.UnixMilli(*g.CreationTime).UTC()
		r.Created = &t
	}
	return r, true
}
