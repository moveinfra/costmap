package datac

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/service/elasticache"
	ectypes "github.com/aws/aws-sdk-go-v2/service/elasticache/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

// elastiCacheAPI is the part of the ElastiCache client the collector uses.
type elastiCacheAPI interface {
	elasticache.DescribeCacheClustersAPIClient
	elasticache.DescribeReplicationGroupsAPIClient
	elasticache.DescribeServerlessCachesAPIClient
}

func init() {
	collect.Register(collect.Collector{Name: "elasticache", Run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
		return collectElastiCache(ctx, e, elasticache.NewFromConfig(e.Cfg))
	}})
}

var cacheEngines = map[string]string{"redis": "Redis", "valkey": "Valkey", "memcached": "Memcached"}

// collectElastiCache lists cache clusters (priced by node hours), replication groups (parents without a cost of
// their own) and serverless caches (usage-based) of one region.
func collectElastiCache(ctx context.Context, e *collect.Env, api elastiCacheAPI) ([]model.Resource, error) {
	s := newScope(e, "elasticache")

	var clusters []ectypes.CacheCluster
	cp := elasticache.NewDescribeCacheClustersPaginator(api, &elasticache.DescribeCacheClustersInput{})
	for cp.HasMorePages() {
		page, err := cp.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list ElastiCache clusters: %w", err)
		}
		clusters = append(clusters, page.CacheClusters...)
	}

	var out []model.Resource
	groupARN := map[string]string{}
	gp := elasticache.NewDescribeReplicationGroupsPaginator(api, &elasticache.DescribeReplicationGroupsInput{})
	for gp.HasMorePages() {
		page, err := gp.NextPage(ctx)
		if err != nil {
			s.gap(gapStatus(err), "ElastiCache replication groups could not be listed ("+errText(err)+"). Their member clusters are still listed and priced.")
			break
		}
		for i := range page.ReplicationGroups {
			g := &page.ReplicationGroups[i]
			id := str(g.ReplicationGroupId)
			r := model.Resource{
				ID:       str(g.ARN),
				Provider: "aws", Category: model.Databases, Kind: "aws.elasticache.replication_group",
				KindLabel: "ElastiCache replication groups", Name: id, ShortID: id, Region: e.Region,
				State: str(g.Status), Type: str(g.CacheNodeType), Created: g.ReplicationGroupCreateTime,
				Attrs: map[string]string{"member_clusters": itoa(int64(len(g.MemberClusters)))},
				Lines: []model.CostLine{collect.FreeLine("Replication group", "No charge of its own: the nodes are billed on the member cache clusters.")},
			}
			if r.ID == "" {
				r.ID = collect.ARN(e.Partition, "elasticache", e.Region, e.AccountID, "replicationgroup:"+id)
			}
			// Description is free text written by the user and is dropped on purpose (SPEC rule 5).
			setAttr(r.Attrs, "engine", str(g.Engine))
			groupARN[id] = r.ID
			out = append(out, r)
		}
	}

	for i := range clusters {
		out = append(out, s.cacheClusterResource(ctx, &clusters[i], groupARN))
	}

	sp := elasticache.NewDescribeServerlessCachesPaginator(api, &elasticache.DescribeServerlessCachesInput{})
	for sp.HasMorePages() {
		page, err := sp.NextPage(ctx)
		if err != nil {
			s.gap(gapStatus(err), "ElastiCache serverless caches could not be listed ("+errText(err)+").")
			break
		}
		for i := range page.ServerlessCaches {
			c := &page.ServerlessCaches[i]
			name := str(c.ServerlessCacheName)
			r := model.Resource{
				ID:       str(c.ARN),
				Provider: "aws", Category: model.Databases, Kind: "aws.elasticache.serverless_cache",
				KindLabel: "ElastiCache serverless caches", Name: name, ShortID: name, Region: e.Region,
				State: str(c.Status), Type: "serverless", Created: c.CreateTime, Attrs: map[string]string{},
				NotPricedReason: usageBased,
			}
			if r.ID == "" {
				r.ID = collect.ARN(e.Partition, "elasticache", e.Region, e.AccountID, "serverlesscache:"+name)
			}
			setAttr(r.Attrs, "engine", str(c.Engine))
			setAttr(r.Attrs, "engine_version", str(c.FullEngineVersion))
			out = append(out, r)
		}
	}
	return out, nil
}

// cacheClusterResource prices one cache cluster: node price x 730 x number of nodes (aws-pricing.md 5.16). The usage
// type is picked by its start ("NodeUsage:*"), which leaves out the extended support surcharge products.
func (s *scope) cacheClusterResource(ctx context.Context, c *ectypes.CacheCluster, groupARN map[string]string) model.Resource {
	id := str(c.CacheClusterId)
	engine := str(c.Engine)
	nodeType := str(c.CacheNodeType)
	nodes := i32(c.NumCacheNodes)
	r := model.Resource{
		ID:       str(c.ARN),
		Provider: "aws", Category: model.Databases, Kind: "aws.elasticache.cluster", KindLabel: "ElastiCache clusters",
		Name: id, ShortID: id, Region: s.e.Region, Zone: str(c.PreferredAvailabilityZone),
		State: str(c.CacheClusterStatus), Type: nodeType, Created: c.CacheClusterCreateTime,
		Attrs: map[string]string{"nodes": itoa(int64(nodes))},
	}
	if r.ID == "" {
		r.ID = collect.ARN(s.e.Partition, "elasticache", s.e.Region, s.e.AccountID, "cluster:"+id)
	}
	setAttr(r.Attrs, "engine", engine)
	setAttr(r.Attrs, "engine_version", str(c.EngineVersion))
	if g := str(c.ReplicationGroupId); g != "" {
		r.Attrs["replication_group"] = g
		if arn, ok := groupARN[g]; ok {
			r.AttachedTo = []string{arn}
		}
	}

	priceEngine, ok := cacheEngines[engine]
	switch {
	case !ok:
		r.NotPricedReason = fmt.Sprintf("No verified list price mapping for cache engine %q.", engine)
	case nodeType == "":
		r.NotPricedReason = "The API did not report a node type."
	case nodes <= 0:
		r.NotPricedReason = "The API did not report the number of cache nodes."
	case str(c.PreferredOutpostArn) != "":
		r.NotPricedReason = "This cluster runs on an AWS Outpost, which CostMap does not price."
	}
	if r.NotPricedReason != "" {
		return r
	}
	p, reason := s.lookup(ctx, price.Query{ServiceCode: "AmazonElastiCache", Filters: map[string]string{
		"productFamily": "Cache Instance", "instanceType": nodeType, "cacheEngine": priceEngine, "locationType": "AWS Region",
	}, UsageType: "NodeUsage:*"}, unitHour, "ElastiCache "+priceEngine+" "+nodeType)
	if reason != "" {
		r.NotPricedReason = reason
		return r
	}
	l := collect.HourlyLine("Node hours", float64(nodes), "node", p)
	l.Note = notIncluded("backup storage, data transfer and extended support surcharges for old engine versions")
	r.Lines = []model.CostLine{l}
	return r
}
