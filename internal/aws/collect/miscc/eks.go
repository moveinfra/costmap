package miscc

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

// eksAPI is the part of the EKS client this collector uses.
type eksAPI interface {
	eks.ListClustersAPIClient
	eks.ListNodegroupsAPIClient
	eks.ListFargateProfilesAPIClient
	eks.DescribeClusterVersionsAPIClient
	DescribeCluster(ctx context.Context, in *eks.DescribeClusterInput, optFns ...func(*eks.Options)) (*eks.DescribeClusterOutput, error)
	DescribeNodegroup(ctx context.Context, in *eks.DescribeNodegroupInput, optFns ...func(*eks.Options)) (*eks.DescribeNodegroupOutput, error)
	DescribeFargateProfile(ctx context.Context, in *eks.DescribeFargateProfileInput, optFns ...func(*eks.Options)) (*eks.DescribeFargateProfileOutput, error)
}

var newEKS = func(cfg awssdk.Config) eksAPI { return eks.NewFromConfig(cfg) }

func init() {
	collect.Register(collect.Collector{
		Name: "eks",
		Run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
			return runEKS(ctx, e, newEKS(e.Cfg))
		},
	})
}

const (
	eksNodegroupNote = "No charge for the node group itself. Its nodes are EC2 instances, which are listed and priced " +
		"under EC2 instances and are not counted again here."
	eksExtendedNote = "This Kubernetes version is in extended support: AWS adds this surcharge to the standard cluster fee."
	eksAutoModeNote = "EKS Auto Mode is on. Its management fee per node is not included."
	eksFargateWhy   = "CostMap cannot read the pods that run under a Fargate profile, so their usage is not priced."
)

// Support states of a Kubernetes version, from eks:DescribeClusterVersions.
const (
	supportStandard = "standard"
	supportExtended = "extended"
	supportUnknown  = "unknown"
)

// eksStandardQuery is the verified filter set 69 of aws-pricing.md.
func eksStandardQuery(region string) price.Query {
	return price.Query{
		ServiceCode: "AmazonEKS", Region: region,
		Filters:  map[string]string{"operation": "CreateOperation", "tiertype": "HAStandard"},
		Contains: map[string]string{"usagetype": "AmazonEKS-Hours:perCluster"},
	}
}

// eksExtendedQuery is the verified filter set 70 of aws-pricing.md: the surcharge that is added to the standard fee.
func eksExtendedQuery(region string) price.Query {
	return price.Query{
		ServiceCode: "AmazonEKS", Region: region,
		Filters: map[string]string{"operation": "ExtendedSupport"},
	}
}

// runEKS lists clusters, managed node groups and Fargate profiles of one region and prices the cluster fee.
func runEKS(ctx context.Context, e *collect.Env, api eksAPI) ([]model.Resource, error) {
	var names []string
	lp := eks.NewListClustersPaginator(api, &eks.ListClustersInput{MaxResults: awssdk.Int32(100)})
	for lp.HasMorePages() {
		page, err := lp.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list EKS clusters: %w", err)
		}
		names = append(names, page.Clusters...)
	}
	if len(names) == 0 {
		return nil, nil
	}

	var clusters []*ekstypes.Cluster
	versions := map[string]bool{}
	for _, name := range names {
		d, err := api.DescribeCluster(ctx, &eks.DescribeClusterInput{Name: awssdk.String(name)})
		if err != nil || d == nil || d.Cluster == nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("describe EKS cluster: %w", ctx.Err())
			}
			if err != nil {
				itemGap(e, "eks", "Could not describe one EKS cluster; it is missing from the list", err)
			} else {
				gap(e, "eks", model.GapPartial, "One EKS cluster returned no details; it is missing from the list.")
			}
			continue
		}
		clusters = append(clusters, d.Cluster)
		if v := str(d.Cluster.Version); v != "" {
			versions[v] = true
		}
	}

	support, err := eksVersionSupport(ctx, api, sortedKeys(versions))
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("describe EKS cluster versions: %w", err)
		}
		itemGap(e, "eks", "Could not read which Kubernetes versions are in extended support; cluster fees are not priced", err)
	}

	var std, ext priceResult
	var out []model.Resource
	for _, c := range clusters {
		r := eksClusterResource(e, c)
		eksPriceCluster(ctx, e, c, support[str(c.Version)], &std, &ext, &r)
		out = append(out, r)

		name := str(c.Name)
		if name == "" {
			continue
		}
		ngs, err := eksNodegroups(ctx, e, api, name, r.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, ngs...)
		fps, err := eksFargateProfiles(ctx, e, api, name, r.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, fps...)
	}
	return out, nil
}

// eksVersionSupport returns the support state per Kubernetes version. A version that AWS does not report, reports
// as unsupported, or reports with conflicting states is absent from the map, which callers read as unknown.
func eksVersionSupport(ctx context.Context, api eksAPI, versions []string) (map[string]string, error) {
	out := map[string]string{}
	if len(versions) == 0 {
		return out, nil
	}
	seen := map[string]map[string]bool{}
	p := eks.NewDescribeClusterVersionsPaginator(api, &eks.DescribeClusterVersionsInput{ClusterVersions: versions})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return map[string]string{}, err
		}
		for _, v := range page.ClusterVersions {
			ver := str(v.ClusterVersion)
			if ver == "" {
				continue
			}
			state := supportUnknown
			switch v.VersionStatus {
			case ekstypes.VersionStatusStandardSupport:
				state = supportStandard
			case ekstypes.VersionStatusExtendedSupport:
				state = supportExtended
			}
			if seen[ver] == nil {
				seen[ver] = map[string]bool{}
			}
			seen[ver][state] = true
		}
	}
	for ver, states := range seen {
		if len(states) != 1 {
			continue
		}
		for s := range states {
			if s != supportUnknown {
				out[ver] = s
			}
		}
	}
	return out, nil
}

// eksClusterResource copies the cost-relevant facts. CertificateAuthority, Identity, Endpoint, role and network
// settings are never read.
func eksClusterResource(e *collect.Env, c *ekstypes.Cluster) model.Resource {
	name := str(c.Name)
	id := str(c.Arn)
	if id == "" {
		id = collect.ARN(e.Partition, "eks", e.Region, e.AccountID, "cluster/"+name)
	}
	attrs := map[string]string{}
	setAttr(attrs, "kubernetes_version", str(c.Version))
	setAttr(attrs, "platform_version", str(c.PlatformVersion))
	if c.UpgradePolicy != nil {
		setAttr(attrs, "upgrade_policy", string(c.UpgradePolicy.SupportType))
	}
	if c.ComputeConfig != nil && c.ComputeConfig.Enabled != nil {
		attrs["auto_mode"] = strconv.FormatBool(*c.ComputeConfig.Enabled)
	}
	if c.ControlPlaneScalingConfig != nil {
		setAttr(attrs, "control_plane_tier", string(c.ControlPlaneScalingConfig.Tier))
	}
	return model.Resource{
		ID: id, Provider: providerID, Category: model.Containers,
		Kind: "aws.eks.cluster", KindLabel: "EKS clusters",
		Name: name, Region: e.Region, State: string(c.Status), Type: "Kubernetes " + str(c.Version),
		Attrs: attrs, Tags: tagsFromMap(c.Tags), Created: timePtr(c.CreatedAt),
	}
}

// eksPriceCluster sets the cluster fee lines or the reason why there are none.
func eksPriceCluster(ctx context.Context, e *collect.Env, c *ekstypes.Cluster, support string, std, ext *priceResult, r *model.Resource) {
	version := str(c.Version)
	tier := ekstypes.ProvisionedControlPlaneTier("")
	if c.ControlPlaneScalingConfig != nil {
		tier = c.ControlPlaneScalingConfig.Tier
	}
	switch {
	case c.OutpostConfig != nil:
		r.NotPricedReason = "Local cluster on AWS Outposts: CostMap has no verified price for it."
		return
	case c.ConnectorConfig != nil:
		r.NotPricedReason = "Cluster registered through the EKS connector: CostMap has no verified price for it."
		return
	case tier != "" && tier != ekstypes.ProvisionedControlPlaneTierStandard:
		r.NotPricedReason = fmt.Sprintf("Provisioned control plane (%s): CostMap does not price this tier yet.", tier)
		return
	case c.Status != ekstypes.ClusterStatusActive && c.Status != ekstypes.ClusterStatusUpdating:
		r.NotPricedReason = fmt.Sprintf("Cluster status is %s; the cluster fee is priced only for clusters that are active.", c.Status)
		return
	case support != supportStandard && support != supportExtended:
		r.Attrs["version_support"] = supportUnknown
		r.NotPricedReason = fmt.Sprintf("Could not determine whether Kubernetes %s is in standard or extended support, "+
			"and the cluster fee depends on it.", version)
		return
	}
	r.Attrs["version_support"] = support

	ps, err := std.get(ctx, e, eksStandardQuery(e.Region), unitsHour)
	if err != nil {
		r.NotPricedReason = collect.NotPriced("the EKS cluster fee", err)
		return
	}
	lines := []model.CostLine{collect.HourlyLine("Cluster fee (standard support)", 1, "cluster", ps)}
	if support == supportExtended {
		pe, err := ext.get(ctx, e, eksExtendedQuery(e.Region), unitsHour)
		if err != nil {
			r.NotPricedReason = collect.NotPriced("EKS extended support", err)
			return
		}
		l := collect.HourlyLine("Extended support surcharge", 1, "cluster", pe)
		l.Note = eksExtendedNote
		lines = append(lines, l)
	}
	if c.ComputeConfig != nil && c.ComputeConfig.Enabled != nil && *c.ComputeConfig.Enabled {
		lines[0].Note = eksAutoModeNote
	}
	r.Lines = lines
}

// eksNodegroups lists the managed node groups of a cluster. They carry no cost of their own.
func eksNodegroups(ctx context.Context, e *collect.Env, api eksAPI, cluster, clusterID string) ([]model.Resource, error) {
	var names []string
	p := eks.NewListNodegroupsPaginator(api, &eks.ListNodegroupsInput{ClusterName: awssdk.String(cluster), MaxResults: awssdk.Int32(100)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("list EKS node groups: %w", err)
			}
			itemGap(e, "eks", "Could not list the node groups of one EKS cluster", err)
			return nil, nil
		}
		names = append(names, page.Nodegroups...)
	}
	var out []model.Resource
	for _, name := range names {
		d, err := api.DescribeNodegroup(ctx, &eks.DescribeNodegroupInput{ClusterName: awssdk.String(cluster), NodegroupName: awssdk.String(name)})
		if ctx.Err() != nil {
			return nil, fmt.Errorf("describe EKS node group: %w", ctx.Err())
		}
		r := model.Resource{
			ID:       collect.ARN(e.Partition, "eks", e.Region, e.AccountID, "nodegroup/"+cluster+"/"+name),
			Provider: providerID, Category: model.Containers,
			Kind: "aws.eks.nodegroup", KindLabel: "EKS node groups",
			Name: name, Region: e.Region, AttachedTo: []string{clusterID},
			Attrs: map[string]string{"cluster": cluster},
			Lines: []model.CostLine{collect.FreeLine("Managed node group", eksNodegroupNote)},
		}
		if err != nil || d == nil || d.Nodegroup == nil {
			if err != nil {
				itemGap(e, "eks", "Could not describe one EKS node group; it is listed without details", err)
			}
			out = append(out, r)
			continue
		}
		ng := d.Nodegroup
		if arn := str(ng.NodegroupArn); arn != "" {
			r.ID = arn
		}
		r.State = string(ng.Status)
		r.Type = strings.Join(ng.InstanceTypes, ", ")
		r.Created = timePtr(ng.CreatedAt)
		r.Tags = tagsFromMap(ng.Tags)
		setAttr(r.Attrs, "instance_types", strings.Join(ng.InstanceTypes, ", "))
		setAttr(r.Attrs, "capacity_type", string(ng.CapacityType))
		setAttr(r.Attrs, "ami_type", string(ng.AmiType))
		if ng.DiskSize != nil {
			r.Attrs["disk_size_gb"] = itoa(int64(*ng.DiskSize))
		}
		if sc := ng.ScalingConfig; sc != nil {
			if sc.DesiredSize != nil {
				r.Attrs["desired_size"] = itoa(int64(*sc.DesiredSize))
			}
			if sc.MinSize != nil {
				r.Attrs["min_size"] = itoa(int64(*sc.MinSize))
			}
			if sc.MaxSize != nil {
				r.Attrs["max_size"] = itoa(int64(*sc.MaxSize))
			}
		}
		if ng.Resources != nil {
			var asgs []string
			for _, a := range ng.Resources.AutoScalingGroups {
				if n := str(a.Name); n != "" {
					asgs = append(asgs, n)
				}
			}
			// The EC2 instances of the group carry the tag aws:autoscaling:groupName with this value.
			setAttr(r.Attrs, "autoscaling_groups", strings.Join(asgs, ", "))
		}
		out = append(out, r)
	}
	return out, nil
}

// eksFargateProfiles lists the Fargate profiles of a cluster. Their usage cannot be read, so they are not priced.
func eksFargateProfiles(ctx context.Context, e *collect.Env, api eksAPI, cluster, clusterID string) ([]model.Resource, error) {
	var names []string
	p := eks.NewListFargateProfilesPaginator(api, &eks.ListFargateProfilesInput{ClusterName: awssdk.String(cluster), MaxResults: awssdk.Int32(100)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("list EKS Fargate profiles: %w", err)
			}
			itemGap(e, "eks", "Could not list the Fargate profiles of one EKS cluster", err)
			return nil, nil
		}
		names = append(names, page.FargateProfileNames...)
	}
	var out []model.Resource
	for _, name := range names {
		r := model.Resource{
			ID:       collect.ARN(e.Partition, "eks", e.Region, e.AccountID, "fargateprofile/"+cluster+"/"+name),
			Provider: providerID, Category: model.Containers,
			Kind: "aws.eks.fargate_profile", KindLabel: "EKS Fargate profiles",
			Name: name, Region: e.Region, AttachedTo: []string{clusterID},
			Attrs:           map[string]string{"cluster": cluster},
			NotPricedReason: eksFargateWhy,
		}
		d, err := api.DescribeFargateProfile(ctx, &eks.DescribeFargateProfileInput{ClusterName: awssdk.String(cluster), FargateProfileName: awssdk.String(name)})
		if ctx.Err() != nil {
			return nil, fmt.Errorf("describe EKS Fargate profile: %w", ctx.Err())
		}
		if err != nil {
			itemGap(e, "eks", "Could not describe one EKS Fargate profile; it is listed without details", err)
		} else if d != nil && d.FargateProfile != nil {
			fp := d.FargateProfile
			if arn := str(fp.FargateProfileArn); arn != "" {
				r.ID = arn
			}
			r.State = string(fp.Status)
			r.Created = timePtr(fp.CreatedAt)
			r.Tags = tagsFromMap(fp.Tags)
		}
		out = append(out, r)
	}
	return out, nil
}
