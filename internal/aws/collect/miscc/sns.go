package miscc

import (
	"context"
	"fmt"
	"strings"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sns"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/model"
)

// snsAPI is the part of the SNS client this collector uses.
type snsAPI interface {
	sns.ListTopicsAPIClient
}

var newSNS = func(cfg awssdk.Config) snsAPI { return sns.NewFromConfig(cfg) }

func init() {
	collect.Register(collect.Collector{
		Name: "sns",
		Run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
			return runSNS(ctx, e, newSNS(e.Cfg))
		},
	})
}

// runSNS lists the topics of one region. Topics are usage-based and not priced in version 1.
func runSNS(ctx context.Context, e *collect.Env, api snsAPI) ([]model.Resource, error) {
	var out []model.Resource
	p := sns.NewListTopicsPaginator(api, &sns.ListTopicsInput{})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list SNS topics: %w", err)
		}
		for _, t := range page.Topics {
			arn := str(t.TopicArn)
			if arn == "" {
				continue
			}
			name := lastSegment(arn, ":")
			typ := "standard"
			if strings.HasSuffix(name, ".fifo") {
				typ = "fifo"
			}
			out = append(out, model.Resource{
				ID: arn, Provider: providerID, Category: model.Other,
				Kind: "aws.sns.topic", KindLabel: "SNS topics",
				Name: name, Region: e.Region, Type: typ,
				NotPricedReason: usageBased,
			})
		}
	}
	return out, nil
}
