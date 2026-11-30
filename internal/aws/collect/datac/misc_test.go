package datac

import (
	"context"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/efs"
	efstypes "github.com/aws/aws-sdk-go-v2/service/efs/types"
	"github.com/aws/aws-sdk-go-v2/service/elasticache"
	ectypes "github.com/aws/aws-sdk-go-v2/service/elasticache/types"
	"github.com/aws/aws-sdk-go-v2/service/opensearch"
	ostypes "github.com/aws/aws-sdk-go-v2/service/opensearch/types"

	"github.com/moveinfra/costmap/internal/model"
)

type fakeElastiCache struct {
	clusters   []ectypes.CacheCluster
	groups     []ectypes.ReplicationGroup
	serverless []ectypes.ServerlessCache

	clusterErr, groupErr, serverlessErr error
}

func (f *fakeElastiCache) DescribeCacheClusters(context.Context, *elasticache.DescribeCacheClustersInput, ...func(*elasticache.Options)) (*elasticache.DescribeCacheClustersOutput, error) {
	if f.clusterErr != nil {
		return nil, f.clusterErr
	}
	return &elasticache.DescribeCacheClustersOutput{CacheClusters: f.clusters}, nil
}

func (f *fakeElastiCache) DescribeReplicationGroups(context.Context, *elasticache.DescribeReplicationGroupsInput, ...func(*elasticache.Options)) (*elasticache.DescribeReplicationGroupsOutput, error) {
	if f.groupErr != nil {
		return nil, f.groupErr
	}
	return &elasticache.DescribeReplicationGroupsOutput{ReplicationGroups: f.groups}, nil
}

func (f *fakeElastiCache) DescribeServerlessCaches(context.Context, *elasticache.DescribeServerlessCachesInput, ...func(*elasticache.Options)) (*elasticache.DescribeServerlessCachesOutput, error) {
	if f.serverlessErr != nil {
		return nil, f.serverlessErr
	}
	return &elasticache.DescribeServerlessCachesOutput{ServerlessCaches: f.serverless}, nil
}

func cacheKey(region, engine, nodeType string) string {
	return pk("AmazonElastiCache", region, "NodeUsage:*", "productFamily", "Cache Instance", "instanceType", nodeType,
		"cacheEngine", engine, "locationType", "AWS Region")
}

func cache(id, engine, nodeType string, nodes int32, group string) ectypes.CacheCluster {
	c := ectypes.CacheCluster{CacheClusterId: aws.String(id), Engine: aws.String(engine), CacheNodeType: aws.String(nodeType),
		NumCacheNodes: aws.Int32(nodes), CacheClusterStatus: aws.String("available"),
		ARN: aws.String("arn:aws:elasticache:eu-central-1:123456789012:cluster:" + id)}
	if group != "" {
		c.ReplicationGroupId = aws.String(group)
	}
	return c
}

func TestElastiCache(t *testing.T) {
	p := newPricer()
	p.flat(cacheKey("eu-central-1", "Redis", "cache.m5.large"), 0.186, "Hrs")
	p.flat(cacheKey("eu-central-1", "Valkey", "cache.m5.large"), 0.1488, "Hrs")
	p.flat(cacheKey("eu-central-1", "Memcached", "cache.m5.large"), 0.186, "Hrs")
	outpost := cache("edge", "redis", "cache.m5.large", 1, "")
	outpost.PreferredOutpostArn = aws.String("arn:aws:outposts:eu-central-1:123456789012:outpost/op-0123456789abcdef0")
	api := &fakeElastiCache{
		clusters: []ectypes.CacheCluster{
			cache("sess-001", "redis", "cache.m5.large", 1, "sess"),
			cache("sess-002", "redis", "cache.m5.large", 1, "sess"),
			cache("vk", "valkey", "cache.m5.large", 1, ""),
			cache("mc", "memcached", "cache.m5.large", 3, ""),
			cache("unknown-engine", "dragonfly", "cache.m5.large", 1, ""),
			cache("unknown-type", "redis", "cache.x9.huge", 1, ""),
			cache("nonodes", "redis", "cache.m5.large", 0, ""),
			outpost,
		},
		groups: []ectypes.ReplicationGroup{{ReplicationGroupId: aws.String("sess"), Status: aws.String("available"),
			ARN:            aws.String("arn:aws:elasticache:eu-central-1:123456789012:replicationgroup:sess"),
			MemberClusters: []string{"sess-001", "sess-002"}, Engine: aws.String("redis"),
			Description: aws.String("free text: sessions for ACME, pw hunter2")}},
		serverless: []ectypes.ServerlessCache{{ServerlessCacheName: aws.String("sl"), Engine: aws.String("valkey"), Status: aws.String("available")}},
	}
	e, gaps := testEnv("eu-central-1", p, newMetrics())
	rs, err := collectElastiCache(context.Background(), e, api)
	if err != nil || len(*gaps) != 0 {
		t.Fatalf("err %v gaps %+v", err, *gaps)
	}
	// Redis: 1 x 0.186 x 730 = 135.78 ; Valkey: 0.1488 x 730 = 108.624 ; Memcached 3 nodes: 3 x 0.186 x 730 = 407.34
	wantMonthly(t, find(t, rs, "sess-001"), 135_780_000)
	wantMonthly(t, find(t, rs, "vk"), 108_624_000)
	mc := find(t, rs, "mc")
	wantMonthly(t, mc, 407_340_000)
	if l := line(t, mc, "Node hours"); l.Quantity != 3 || l.Formula != "3 x $0.186/h x 730 h" || !strings.Contains(l.Note, "extended support") {
		t.Errorf("memcached line %+v", l)
	}
	g := find(t, rs, "sess")
	if g.Kind != "aws.elasticache.replication_group" || len(g.Lines) != 1 || g.Lines[0].Basis != model.BasisFree || g.NotPricedReason != "" {
		t.Errorf("replication group %+v", g)
	}
	// the description is free text written by the user: it must not leave the collector
	for _, r := range rs {
		if _, has := r.Attrs["description"]; has {
			t.Errorf("%s: description attribute kept", r.Name)
		}
		for k, v := range r.Attrs {
			if strings.Contains(v, "hunter2") || strings.Contains(v, "ACME") {
				t.Errorf("%s: attribute %s carries the description text %q", r.Name, k, v)
			}
		}
	}
	if m := find(t, rs, "sess-002"); len(m.AttachedTo) != 1 || m.AttachedTo[0] != g.ID || m.Kind != "aws.elasticache.cluster" ||
		m.Category != model.Databases {
		t.Errorf("member %+v", m)
	}
	wantNotPriced(t, find(t, rs, "unknown-engine"), "cache engine \"dragonfly\"")
	wantNotPriced(t, find(t, rs, "unknown-type"), "No list price found for ElastiCache Redis cache.x9.huge")
	wantNotPriced(t, find(t, rs, "nonodes"), "number of cache nodes")
	wantNotPriced(t, find(t, rs, "edge"), "Outpost")
	sl := find(t, rs, "sl")
	wantNotPriced(t, sl, "Usage-based; CostMap does not price it yet.")
	if sl.ID != "arn:aws:elasticache:eu-central-1:123456789012:serverlesscache:sl" {
		t.Errorf("serverless id %q", sl.ID)
	}

	// secondary listings failing are gaps; the clusters are still priced
	api.groupErr, api.serverlessErr = apiErr{"AccessDenied"}, apiErr{"InvalidParameterValue"}
	e, gaps = testEnv("eu-central-1", p, newMetrics())
	rs, err = collectElastiCache(context.Background(), e, api)
	if err != nil {
		t.Fatal(err)
	}
	wantGap(t, *gaps, model.GapDenied, "replication groups")
	wantGap(t, *gaps, model.GapError, "serverless caches")
	wantMonthly(t, find(t, rs, "sess-001"), 135_780_000)
	if len(find(t, rs, "sess-001").AttachedTo) != 0 {
		t.Error("no parent when the groups are unknown")
	}
	api.clusterErr = apiErr{"AccessDenied"}
	if _, err := collectElastiCache(context.Background(), e, api); err == nil {
		t.Fatal("want error when clusters cannot be listed")
	}
}

type fakeOpenSearch struct {
	names    []string
	domains  map[string]ostypes.DomainStatus
	listErr  error
	descErr  error
	requests [][]string
}

func (f *fakeOpenSearch) ListDomainNames(context.Context, *opensearch.ListDomainNamesInput, ...func(*opensearch.Options)) (*opensearch.ListDomainNamesOutput, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := &opensearch.ListDomainNamesOutput{}
	for _, n := range f.names {
		out.DomainNames = append(out.DomainNames, ostypes.DomainInfo{DomainName: aws.String(n)})
	}
	return out, nil
}

func (f *fakeOpenSearch) DescribeDomains(_ context.Context, in *opensearch.DescribeDomainsInput, _ ...func(*opensearch.Options)) (*opensearch.DescribeDomainsOutput, error) {
	f.requests = append(f.requests, in.DomainNames)
	if f.descErr != nil {
		return nil, f.descErr
	}
	out := &opensearch.DescribeDomainsOutput{}
	for _, n := range in.DomainNames {
		if d, ok := f.domains[n]; ok {
			out.DomainStatusList = append(out.DomainStatusList, d)
		}
	}
	return out, nil
}

func TestOpenSearchListedNotPriced(t *testing.T) {
	api := &fakeOpenSearch{domains: map[string]ostypes.DomainStatus{}}
	for _, n := range []string{"d1", "d2", "d3", "d4", "d5", "d6", "d7"} {
		api.names = append(api.names, n)
		api.domains[n] = ostypes.DomainStatus{DomainName: aws.String(n), ARN: aws.String("arn:aws:es:eu-central-1:123456789012:domain/" + n),
			AccessPolicies: aws.String(`{"Statement":"do-not-copy"}`), EngineVersion: aws.String("OpenSearch_2.11"),
			ClusterConfig: &ostypes.ClusterConfig{InstanceType: "m6g.large.search", InstanceCount: aws.Int32(3),
				DedicatedMasterEnabled: aws.Bool(true), DedicatedMasterType: "m6g.large.search", DedicatedMasterCount: aws.Int32(3)},
			EBSOptions: &ostypes.EBSOptions{EBSEnabled: aws.Bool(true), VolumeType: ostypes.VolumeTypeGp3, VolumeSize: aws.Int32(100)}}
	}
	gone := api.domains["d6"]
	gone.Deleted = aws.Bool(true)
	api.domains["d6"] = gone
	delete(api.domains, "d7") // listed but not described
	e, gaps := testEnv("eu-central-1", newPricer(), newMetrics())
	rs, err := collectOpenSearch(context.Background(), e, api)
	if err != nil || len(*gaps) != 0 {
		t.Fatalf("err %v gaps %+v", err, *gaps)
	}
	if len(api.requests) != 2 || len(api.requests[0]) != 5 || len(api.requests[1]) != 2 {
		t.Errorf("DescribeDomains must be called in chunks of 5: %v", api.requests)
	}
	if len(rs) != 6 { // d6 is being deleted and is left out
		t.Fatalf("resources %d", len(rs))
	}
	d1 := find(t, rs, "d1")
	wantNotPriced(t, d1, "no verified list price for Amazon OpenSearch Service")
	if d1.Kind != "aws.opensearch.domain" || d1.Type != "m6g.large.search" || d1.Attrs["data_nodes"] != "3" ||
		d1.Attrs["master_nodes"] != "3" || d1.Attrs["ebs_gb_per_data_node"] != "100" || d1.Attrs["ebs_volume_type"] != "gp3" {
		t.Errorf("domain %+v", d1)
	}
	for k, v := range d1.Attrs {
		if strings.Contains(v, "do-not-copy") {
			t.Errorf("attribute %s leaks the access policy", k)
		}
	}
	wantNotPriced(t, find(t, rs, "d7"), "domain details could not be read")

	api.descErr = apiErr{"AccessDeniedException"}
	rs, err = collectOpenSearch(context.Background(), e, api)
	if err != nil || len(rs) != 7 {
		t.Fatalf("err %v n %d", err, len(rs))
	}
	wantGap(t, *gaps, model.GapDenied, "could not be described")
	api.listErr = apiErr{"AccessDeniedException"}
	if _, err := collectOpenSearch(context.Background(), e, api); err == nil {
		t.Fatal("want error when domains cannot be listed")
	}
}

type fakeEFS struct {
	fs  []efstypes.FileSystemDescription
	err error
}

func (f *fakeEFS) DescribeFileSystems(context.Context, *efs.DescribeFileSystemsInput, ...func(*efs.Options)) (*efs.DescribeFileSystemsOutput, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &efs.DescribeFileSystemsOutput{FileSystems: f.fs}, nil
}

func efsKey(region, class, usage string) string {
	return pk("AmazonEFS", region, usage, "productFamily", "Storage", "storageClass", class)
}

func fileSystem(id string, std, ia, archive float64) efstypes.FileSystemDescription {
	g := func(v float64) *int64 { return aws.Int64(int64(v * (1 << 30))) }
	return efstypes.FileSystemDescription{FileSystemId: aws.String(id), Name: aws.String(id),
		FileSystemArn:  aws.String("arn:aws:elasticfilesystem:eu-central-1:123456789012:file-system/" + id),
		LifeCycleState: efstypes.LifeCycleStateAvailable, ThroughputMode: efstypes.ThroughputModeElastic,
		SizeInBytes: &efstypes.FileSystemSize{Value: int64((std + ia + archive) * (1 << 30)), ValueInStandard: g(std),
			ValueInIA: g(ia), ValueInArchive: g(archive)},
		Tags: []efstypes.Tag{{Key: aws.String("Project"), Value: aws.String("web")}, {Key: aws.String("token"), Value: aws.String("do-not-copy")}}}
}

func TestEFS(t *testing.T) {
	p := newPricer()
	p.flat(efsKey("eu-central-1", "General Purpose", ""), 0.36, "GB-Mo")
	p.flat(efsKey("eu-central-1", "Infrequent Access", "IATimedStorage-ByteHrs"), 0.0266, "GB-Mo")
	p.flat(efsKey("eu-central-1", "Archive", "ArchiveTimedStorage-ByteHrs"), 0.01, "GB-Mo")
	p.flat(efsKey("eu-central-1", "One Zone-General Purpose", ""), 0.192, "GB-Mo")
	p.flat(efsKey("eu-central-1", "One Zone-Infrequent Access", ""), 0.0142, "GB-Mo")
	p.flat(pk("AmazonEFS", "eu-central-1", "", "productFamily", "Provisioned Throughput", "throughputClass", "Provisioned"), 7.2, "MiBps-Mo")

	oneZone := fileSystem("fs-onezone", 50, 100, 0)
	oneZone.AvailabilityZoneName = aws.String("eu-central-1a")
	oneZoneArchive := fileSystem("fs-onezone-archive", 50, 0, 10)
	oneZoneArchive.AvailabilityZoneName = aws.String("eu-central-1a")
	provisioned := fileSystem("fs-provisioned", 10, 0, 0)
	provisioned.ThroughputMode = efstypes.ThroughputModeProvisioned
	provisioned.ProvisionedThroughputInMibps = aws.Float64(10)
	noSize := fileSystem("fs-nosize", 1, 0, 0)
	noSize.SizeInBytes = nil
	api := &fakeEFS{fs: []efstypes.FileSystemDescription{fileSystem("fs-all", 10, 100, 1000), fileSystem("fs-std", 2.5, 0, 0),
		oneZone, oneZoneArchive, provisioned, noSize, fileSystem("fs-empty", 0, 0, 0)}}
	e, gaps := testEnv("eu-central-1", p, newMetrics())
	rs, err := collectEFS(context.Background(), e, api)
	if err != nil || len(*gaps) != 0 {
		t.Fatalf("err %v gaps %+v", err, *gaps)
	}
	// 10 x 0.36 = 3.60 ; 100 x 0.0266 = 2.66 ; 1000 x 0.01 = 10.00 ; total 16.26
	all := find(t, rs, "fs-all")
	wantMonthly(t, all, 16_260_000)
	if len(all.Lines) != 3 || all.Kind != "aws.efs.filesystem" || all.Category != model.Storage || all.Type != "Regional" ||
		len(all.Tags) != 1 || all.Tags["Project"] != "web" || all.Attrs["size_gb"] != "1110" {
		t.Errorf("fs-all %+v", all)
	}
	// 2.5 x 0.36 = 0.90, and no lines for the empty classes
	std := find(t, rs, "fs-std")
	wantMonthly(t, std, 900_000)
	if len(std.Lines) != 1 {
		t.Errorf("fs-std lines %+v", std.Lines)
	}
	// One Zone: 50 x 0.192 = 9.60 ; 100 x 0.0142 = 1.42 ; total 11.02
	oz := find(t, rs, "fs-onezone")
	wantMonthly(t, oz, 11_020_000)
	if oz.Type != "One Zone" || oz.Zone != "eu-central-1a" {
		t.Errorf("one zone %+v", oz)
	}
	wantNotPriced(t, find(t, rs, "fs-onezone-archive"), "Archive class")
	// provisioned throughput: storage 10 x 0.36 = 3.60 in the estimate ; 10 MiB/s x 7.20 = 72.00 only as an upper bound
	pv := find(t, rs, "fs-provisioned")
	wantMonthly(t, pv, 3_600_000)
	if up, _ := pv.UpTo(); up != 72_000_000 {
		t.Errorf("provisioned throughput upper bound %d", up)
	}
	wantNotPriced(t, find(t, rs, "fs-nosize"), "size per storage class")
	wantMonthly(t, find(t, rs, "fs-empty"), 0)

	// a missing price for one class makes the file system not priced
	e2, _ := testEnv("us-east-1", p, newMetrics())
	rs, _ = collectEFS(context.Background(), e2, api)
	wantNotPriced(t, find(t, rs, "fs-all"), "No list price found for EFS Standard storage")

	if _, err := collectEFS(context.Background(), e, &fakeEFS{err: apiErr{"AccessDenied"}}); err == nil ||
		!strings.Contains(err.Error(), "list EFS file systems") {
		t.Fatalf("err = %v", err)
	}
}
