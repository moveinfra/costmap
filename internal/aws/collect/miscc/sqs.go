package miscc

import (
	"context"
	"fmt"
	"strings"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/model"
)

// sqsAPI is the part of the SQS client this collector uses. GetQueueAttributes is itself a billed request and
// receiving messages reads customer data, so neither is here.
type sqsAPI interface {
	sqs.ListQueuesAPIClient
}

var newSQS = func(cfg awssdk.Config) sqsAPI { return sqs.NewFromConfig(cfg) }

func init() {
	collect.Register(collect.Collector{
		Name: "sqs",
		Run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
			return runSQS(ctx, e, newSQS(e.Cfg))
		},
	})
}

// runSQS lists the queues of one region. Queues are usage-based and not priced in version 1.
func runSQS(ctx context.Context, e *collect.Env, api sqsAPI) ([]model.Resource, error) {
	var out []model.Resource
	// MaxResults must be set, otherwise the API returns no NextToken.
	p := sqs.NewListQueuesPaginator(api, &sqs.ListQueuesInput{MaxResults: awssdk.Int32(1000)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list SQS queues: %w", err)
		}
		for _, u := range page.QueueUrls {
			name, account := parseQueueURL(u)
			if name == "" {
				continue
			}
			if account == "" {
				account = e.AccountID
			}
			typ := "standard"
			if strings.HasSuffix(name, ".fifo") {
				typ = "fifo"
			}
			out = append(out, model.Resource{
				ID: collect.ARN(e.Partition, "sqs", e.Region, account, name), Provider: providerID, Category: model.Other,
				Kind: "aws.sqs.queue", KindLabel: "SQS queues",
				Name: name, Region: e.Region, Type: typ,
				NotPricedReason: usageBased,
			})
		}
	}
	return out, nil
}

// parseQueueURL returns the queue name (last path segment) and the owning account (the segment before it, when it
// is a 12-digit number) of a queue URL such as https://sqs.<region>.amazonaws.com/<account>/<name>.
func parseQueueURL(u string) (name, account string) {
	u = strings.TrimRight(strings.TrimSpace(u), "/")
	parts := strings.Split(u, "/")
	if len(parts) == 0 {
		return "", ""
	}
	name = parts[len(parts)-1]
	if strings.Contains(name, ":") || name == "" {
		return "", ""
	}
	if len(parts) >= 2 {
		a := parts[len(parts)-2]
		if len(a) == 12 && strings.Trim(a, "0123456789") == "" {
			account = a
		}
	}
	return name, account
}
