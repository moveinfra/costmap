package miscc

import (
	"context"
	"fmt"
	"strings"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	lambdatypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/model"
)

// lambdaAPI is the part of the Lambda client this collector uses.
type lambdaAPI interface {
	lambda.ListFunctionsAPIClient
}

var newLambda = func(cfg awssdk.Config) lambdaAPI { return lambda.NewFromConfig(cfg) }

func init() {
	collect.Register(collect.Collector{
		Name: "lambda",
		Run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
			return runLambda(ctx, e, newLambda(e.Cfg))
		},
	})
}

// runLambda lists the functions of one region. Functions are listed and not priced: the cost is purely usage-based
// and the notes do not verify the CloudWatch side of the formula (the FunctionName dimension and the Duration
// statistic are marked not verified), and the free allowance and the duration tiers are account-wide.
func runLambda(ctx context.Context, e *collect.Env, api lambdaAPI) ([]model.Resource, error) {
	var out []model.Resource
	p := lambda.NewListFunctionsPaginator(api, &lambda.ListFunctionsInput{})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list Lambda functions: %w", err)
		}
		for i := range page.Functions {
			if r, ok := lambdaResource(e, &page.Functions[i]); ok {
				out = append(out, r)
			}
		}
	}
	return out, nil
}

// lambdaResource copies the cost-relevant facts of a function. It is the boundary where sensitive fields are
// dropped: Environment (variables and error text), Description, Role, VpcConfig, KMSKeyArn, layers and file system
// settings are never read.
func lambdaResource(e *collect.Env, f *lambdatypes.FunctionConfiguration) (model.Resource, bool) {
	name := str(f.FunctionName)
	id := str(f.FunctionArn)
	if id == "" {
		if name == "" {
			return model.Resource{}, false
		}
		id = collect.ARN(e.Partition, "lambda", e.Region, e.AccountID, "function:"+name)
	}
	attrs := map[string]string{}
	if f.MemorySize != nil {
		attrs["memory_mb"] = itoa(int64(*f.MemorySize))
	}
	if f.Timeout != nil {
		attrs["timeout_seconds"] = itoa(int64(*f.Timeout))
	}
	archs := make([]string, 0, len(f.Architectures))
	for _, a := range f.Architectures {
		archs = append(archs, string(a))
	}
	setAttr(attrs, "architecture", strings.Join(archs, ", "))
	if f.EphemeralStorage != nil && f.EphemeralStorage.Size != nil {
		attrs["ephemeral_storage_mb"] = itoa(int64(*f.EphemeralStorage.Size))
	}
	setAttr(attrs, "package_type", string(f.PackageType))
	if f.CodeSize > 0 {
		attrs["code_size_bytes"] = itoa(f.CodeSize)
	}
	setAttr(attrs, "last_modified", str(f.LastModified))
	typ := string(f.Runtime)
	if typ == "" && f.PackageType == lambdatypes.PackageTypeImage {
		typ = "container image"
	}
	return model.Resource{
		ID: id, Provider: providerID, Category: model.Compute,
		Kind: "aws.lambda.function", KindLabel: "Lambda functions",
		Name: name, Region: e.Region, State: string(f.State), Type: typ,
		Attrs:           attrs,
		NotPricedReason: usageBased,
	}, true
}
