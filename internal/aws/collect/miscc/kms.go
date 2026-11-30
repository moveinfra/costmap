package miscc

import (
	"context"
	"fmt"
	"sort"
	"strconv"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	kmstypes "github.com/aws/aws-sdk-go-v2/service/kms/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

// kmsAPI is the part of the KMS client this collector uses. It has no call that uses a key.
type kmsAPI interface {
	kms.ListKeysAPIClient
	kms.ListAliasesAPIClient
	DescribeKey(ctx context.Context, in *kms.DescribeKeyInput, optFns ...func(*kms.Options)) (*kms.DescribeKeyOutput, error)
}

var newKMS = func(cfg awssdk.Config) kmsAPI { return kms.NewFromConfig(cfg) }

func init() {
	collect.Register(collect.Collector{
		Name: "kms",
		Run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
			return runKMS(ctx, e, newKMS(e.Cfg))
		},
	})
}

const (
	kmsKeyNote = "Monthly fee of the key itself. Requests and the extra key versions that rotation creates are not included."
	// The two reasons below exist because the notes mark these billing rules as not verified (aws-pricing.md 5.18,
	// aws-inventory.md section 10 item 22). CostMap shows no price instead of an unverified zero.
	kmsAWSManagedReason = "AWS managed key. The AWS pricing page says these keys have no monthly fee; that is not verified " +
		"by CostMap, so it shows no price."
	kmsPendingReason = "Key is pending deletion. Whether AWS still bills it is not verified, so it is not priced."
)

// kmsKeyQuery is the verified filter set 96 of aws-pricing.md. The service code is lower case.
func kmsKeyQuery(region string) price.Query {
	return price.Query{
		ServiceCode: "awskms", Region: region,
		Filters: map[string]string{"productFamily": "Encryption Key"},
	}
}

// runKMS lists every key of one region. Customer managed keys that are not pending deletion get the key-month price.
func runKMS(ctx context.Context, e *collect.Env, api kmsAPI) ([]model.Resource, error) {
	type entry struct{ id, arn string }
	var keys []entry
	p := kms.NewListKeysPaginator(api, &kms.ListKeysInput{Limit: awssdk.Int32(1000)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list KMS keys: %w", err)
		}
		for _, k := range page.Keys {
			if str(k.KeyId) == "" {
				continue
			}
			keys = append(keys, entry{id: str(k.KeyId), arn: str(k.KeyArn)})
		}
	}
	if len(keys) == 0 {
		return nil, nil
	}

	aliases, err := kmsAliases(ctx, api)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("list KMS aliases: %w", err)
		}
		itemGap(e, "kms", "Could not list key aliases, keys are shown without names", err)
	}

	var keyPrice priceResult
	var out []model.Resource
	failed := 0
	var firstErr error
	for _, k := range keys {
		id := k.arn
		if id == "" {
			id = collect.ARN(e.Partition, "kms", e.Region, e.AccountID, "key/"+k.id)
		}
		r := model.Resource{
			ID: id, Provider: providerID, Category: model.Other,
			Kind: "aws.kms.key", KindLabel: "KMS keys",
			Name: aliases[k.id], ShortID: shortKeyID(k.id), Region: e.Region,
		}
		d, err := api.DescribeKey(ctx, &kms.DescribeKeyInput{KeyId: awssdk.String(k.id)})
		if err != nil || d == nil || d.KeyMetadata == nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("describe KMS key: %w", ctx.Err())
			}
			failed++
			code := "no details returned"
			if err != nil {
				code = errCode(err)
				if firstErr == nil {
					firstErr = err
				}
			}
			r.NotPricedReason = "Could not read the details of this key (" + code + "), so CostMap cannot tell whether it is billed."
			out = append(out, r)
			continue
		}
		m := d.KeyMetadata
		r.State = string(m.KeyState)
		r.Type = string(m.KeySpec)
		r.Created = timePtr(m.CreationDate)
		attrs := map[string]string{}
		setAttr(attrs, "key_manager", string(m.KeyManager))
		setAttr(attrs, "key_usage", string(m.KeyUsage))
		setAttr(attrs, "origin", string(m.Origin))
		if m.MultiRegion != nil {
			attrs["multi_region"] = strconv.FormatBool(*m.MultiRegion)
		}
		setAttr(attrs, "deletion_date", day(m.DeletionDate))
		r.Attrs = attrs

		switch {
		case m.KeyManager == kmstypes.KeyManagerTypeAws:
			r.NotPricedReason = kmsAWSManagedReason
		case m.KeyManager != kmstypes.KeyManagerTypeCustomer:
			r.NotPricedReason = "Unknown key manager; not priced."
		case m.KeyState == kmstypes.KeyStatePendingDeletion || m.KeyState == kmstypes.KeyStatePendingReplicaDeletion:
			r.NotPricedReason = kmsPendingReason
		default:
			pr, err := keyPrice.get(ctx, e, kmsKeyQuery(e.Region), unitsKey)
			if err != nil {
				r.NotPricedReason = collect.NotPriced("a KMS key", err)
				break
			}
			line := collect.MonthlyLine("Customer managed key", 1, "key-month", pr)
			line.Note = kmsKeyNote
			r.Lines = []model.CostLine{line}
		}
		out = append(out, r)
	}
	if failed > 0 {
		what := fmt.Sprintf("Could not read the details of %d of %d keys; they are listed without a price", failed, len(keys))
		if firstErr != nil {
			itemGap(e, "kms", what, firstErr)
		} else {
			gap(e, "kms", model.GapPartial, what+".")
		}
	}
	return out, nil
}

// kmsAliases maps a key id to its alias name. A key with several aliases gets the first in alphabetical order.
// The predefined aliases alias/aws/<service> without a target key are skipped.
func kmsAliases(ctx context.Context, api kmsAPI) (map[string]string, error) {
	byKey := map[string][]string{}
	p := kms.NewListAliasesPaginator(api, &kms.ListAliasesInput{Limit: awssdk.Int32(100)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return map[string]string{}, err
		}
		for _, a := range page.Aliases {
			if str(a.TargetKeyId) == "" || str(a.AliasName) == "" {
				continue
			}
			byKey[str(a.TargetKeyId)] = append(byKey[str(a.TargetKeyId)], str(a.AliasName))
		}
	}
	out := make(map[string]string, len(byKey))
	for k, names := range byKey {
		sort.Strings(names)
		out[k] = names[0]
	}
	return out, nil
}

func shortKeyID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}
