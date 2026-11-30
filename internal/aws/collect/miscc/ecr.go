package miscc

import (
	"context"
	"fmt"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/model"
)

// ecrAPI is the part of the ECR client this collector uses.
type ecrAPI interface {
	ecr.DescribeRepositoriesAPIClient
}

var newECR = func(cfg awssdk.Config) ecrAPI { return ecr.NewFromConfig(cfg) }

func init() {
	collect.Register(collect.Collector{
		Name: "ecr",
		Run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
			return runECR(ctx, e, newECR(e.Cfg))
		},
	})
}

// runECR lists the repositories of one region. They are not priced: the notes have no verified ECR storage price,
// and the image sizes AWS reports only give an upper bound because shared layers are stored once.
func runECR(ctx context.Context, e *collect.Env, api ecrAPI) ([]model.Resource, error) {
	var out []model.Resource
	p := ecr.NewDescribeRepositoriesPaginator(api, &ecr.DescribeRepositoriesInput{MaxResults: awssdk.Int32(1000)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("describe ECR repositories: %w", err)
		}
		for _, repo := range page.Repositories {
			name := str(repo.RepositoryName)
			id := str(repo.RepositoryArn)
			if id == "" {
				if name == "" {
					continue
				}
				id = collect.ARN(e.Partition, "ecr", e.Region, e.AccountID, "repository/"+name)
			}
			out = append(out, model.Resource{
				ID: id, Provider: providerID, Category: model.Containers,
				Kind: "aws.ecr.repository", KindLabel: "ECR repositories",
				Name: name, Region: e.Region, Created: timePtr(repo.CreatedAt),
				NotPricedReason: usageBased,
			})
		}
	}
	return out, nil
}
