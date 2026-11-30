package datac

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/service/opensearch"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/model"
)

// openSearchAPI is the part of the OpenSearch client the collector uses.
type openSearchAPI interface {
	ListDomainNames(ctx context.Context, in *opensearch.ListDomainNamesInput, optFns ...func(*opensearch.Options)) (*opensearch.ListDomainNamesOutput, error)
	DescribeDomains(ctx context.Context, in *opensearch.DescribeDomainsInput, optFns ...func(*opensearch.Options)) (*opensearch.DescribeDomainsOutput, error)
}

func init() {
	collect.Register(collect.Collector{Name: "opensearch", Run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
		return collectOpenSearch(ctx, e, opensearch.NewFromConfig(e.Cfg))
	}})
}

// openSearchChunk is how many domain names go into one DescribeDomains call.
const openSearchChunk = 5

// openSearchReason says why domains are listed without a price: the pricing research has no verified filter set for
// OpenSearch instance hours or its EBS storage.
const openSearchReason = "CostMap has no verified list price for Amazon OpenSearch Service yet."

// collectOpenSearch lists the OpenSearch domains of one region with the facts that drive their cost. Access
// policies and security options are never copied.
func collectOpenSearch(ctx context.Context, e *collect.Env, api openSearchAPI) ([]model.Resource, error) {
	s := newScope(e, "opensearch")
	list, err := api.ListDomainNames(ctx, &opensearch.ListDomainNamesInput{})
	if err != nil {
		return nil, fmt.Errorf("list OpenSearch domains: %w", err)
	}
	var names []string
	for _, d := range list.DomainNames {
		if n := str(d.DomainName); n != "" {
			names = append(names, n)
		}
	}

	var out []model.Resource
	for start := 0; start < len(names); start += openSearchChunk {
		end := start + openSearchChunk
		if end > len(names) {
			end = len(names)
		}
		chunk := names[start:end]
		described := map[string]bool{}
		resp, err := api.DescribeDomains(ctx, &opensearch.DescribeDomainsInput{DomainNames: chunk})
		if err != nil {
			s.gap(gapStatus(err), "Some OpenSearch domains could not be described ("+errText(err)+").")
		} else {
			for i := range resp.DomainStatusList {
				d := &resp.DomainStatusList[i]
				if boolv(d.Deleted) {
					described[str(d.DomainName)] = true
					continue
				}
				name := str(d.DomainName)
				described[name] = true
				r := model.Resource{
					ID:       str(d.ARN),
					Provider: "aws", Category: model.Databases, Kind: "aws.opensearch.domain", KindLabel: "OpenSearch domains",
					Name: name, ShortID: name, Region: e.Region, State: "active", Attrs: map[string]string{},
					NotPricedReason: openSearchReason,
				}
				if r.ID == "" {
					r.ID = collect.ARN(e.Partition, "es", e.Region, e.AccountID, "domain/"+name)
				}
				if boolv(d.Processing) {
					r.State = "processing"
				}
				setAttr(r.Attrs, "engine_version", str(d.EngineVersion))
				if c := d.ClusterConfig; c != nil {
					r.Type = string(c.InstanceType)
					if c.InstanceCount != nil {
						r.Attrs["data_nodes"] = itoa(int64(*c.InstanceCount))
					}
					if boolv(c.DedicatedMasterEnabled) {
						r.Attrs["master_node_type"] = string(c.DedicatedMasterType)
						r.Attrs["master_nodes"] = itoa(int64(i32(c.DedicatedMasterCount)))
					}
					if boolv(c.WarmEnabled) {
						r.Attrs["warm_node_type"] = string(c.WarmType)
						r.Attrs["warm_nodes"] = itoa(int64(i32(c.WarmCount)))
					}
					r.Attrs["zone_awareness"] = yesNo(boolv(c.ZoneAwarenessEnabled))
				}
				if b := d.EBSOptions; b != nil && boolv(b.EBSEnabled) {
					setAttr(r.Attrs, "ebs_volume_type", string(b.VolumeType))
					if b.VolumeSize != nil {
						r.Attrs["ebs_gb_per_data_node"] = itoa(int64(*b.VolumeSize))
					}
					if b.Iops != nil {
						r.Attrs["ebs_iops"] = itoa(int64(*b.Iops))
					}
					if b.Throughput != nil {
						r.Attrs["ebs_throughput_mibps"] = itoa(int64(*b.Throughput))
					}
				}
				out = append(out, r)
			}
		}
		// A domain that was listed but not described is still shown, so that nothing disappears silently.
		for _, name := range chunk {
			if described[name] {
				continue
			}
			out = append(out, model.Resource{
				ID:       collect.ARN(e.Partition, "es", e.Region, e.AccountID, "domain/"+name),
				Provider: "aws", Category: model.Databases, Kind: "aws.opensearch.domain", KindLabel: "OpenSearch domains",
				Name: name, ShortID: name, Region: e.Region,
				NotPricedReason: "The domain details could not be read. " + openSearchReason,
			})
		}
	}
	return out, nil
}
