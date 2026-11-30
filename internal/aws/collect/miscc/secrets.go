package miscc

import (
	"context"
	"fmt"
	"strconv"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	smtypes "github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

// secretsAPI is the part of the Secrets Manager client this collector uses. It deliberately has no method that
// returns a secret value: GetSecretValue and BatchGetSecretValue cannot be called through it.
type secretsAPI interface {
	secretsmanager.ListSecretsAPIClient
}

var newSecrets = func(cfg awssdk.Config) secretsAPI { return secretsmanager.NewFromConfig(cfg) }

func init() {
	collect.Register(collect.Collector{
		Name: "secretsmanager",
		Run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
			return runSecrets(ctx, e, newSecrets(e.Cfg))
		},
	})
}

const secretNote = "Monthly fee of the secret itself. API requests are not included."

// secretQuery is the verified filter set 97 of aws-pricing.md.
func secretQuery(region string) price.Query {
	return price.Query{
		ServiceCode: "AWSSecretsManager", Region: region,
		Filters: map[string]string{"productFamily": "Secret"},
	}
}

// runSecrets lists the secrets of one region (metadata only) and prices each at the secret-month price.
func runSecrets(ctx context.Context, e *collect.Env, api secretsAPI) ([]model.Resource, error) {
	var out []model.Resource
	var secretPrice priceResult
	p := secretsmanager.NewListSecretsPaginator(api, &secretsmanager.ListSecretsInput{MaxResults: awssdk.Int32(100)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list secrets: %w", err)
		}
		for i := range page.SecretList {
			s := &page.SecretList[i]
			r, ok := secretResource(e, s)
			if !ok {
				continue
			}
			if s.DeletedDate != nil {
				r.NotPricedReason = "Secret is scheduled for deletion. Whether AWS still bills it is not verified, so it is not priced."
				out = append(out, r)
				continue
			}
			pr, err := secretPrice.get(ctx, e, secretQuery(e.Region), unitsSecret)
			if err != nil {
				r.NotPricedReason = collect.NotPriced("a Secrets Manager secret", err)
			} else {
				line := collect.MonthlyLine("Secret", 1, "secret-month", pr)
				line.Note = secretNote
				r.Lines = []model.CostLine{line}
			}
			out = append(out, r)
		}
	}
	return out, nil
}

// secretResource copies metadata only. The description is free text and is dropped; tags are filtered.
func secretResource(e *collect.Env, s *smtypes.SecretListEntry) (model.Resource, bool) {
	name := str(s.Name)
	id := str(s.ARN)
	if id == "" {
		if name == "" {
			return model.Resource{}, false
		}
		id = collect.ARN(e.Partition, "secretsmanager", e.Region, e.AccountID, "secret:"+name)
	}
	attrs := map[string]string{}
	setAttr(attrs, "last_accessed", day(s.LastAccessedDate))
	setAttr(attrs, "last_changed", day(s.LastChangedDate))
	setAttr(attrs, "deleted_date", day(s.DeletedDate))
	setAttr(attrs, "primary_region", str(s.PrimaryRegion))
	setAttr(attrs, "owning_service", str(s.OwningService))
	if s.RotationEnabled != nil {
		attrs["rotation_enabled"] = strconv.FormatBool(*s.RotationEnabled)
	}
	tags := map[string]string{}
	for _, t := range s.Tags {
		if t.Key != nil && t.Value != nil {
			tags[*t.Key] = *t.Value
		}
	}
	state := ""
	if s.DeletedDate != nil {
		state = "scheduled for deletion"
	}
	return model.Resource{
		ID: id, Provider: providerID, Category: model.Other,
		Kind: "aws.secretsmanager.secret", KindLabel: "Secrets Manager secrets",
		Name: name, Region: e.Region, State: state,
		Attrs: attrs, Tags: tagsFromMap(tags), Created: timePtr(s.CreatedDate),
	}, true
}
