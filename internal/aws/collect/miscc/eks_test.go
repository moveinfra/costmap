package miscc

import (
	"context"
	"errors"
	"strings"
	"testing"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"

	"github.com/moveinfra/costmap/internal/model"
)

type fakeEKS struct {
	clusters     map[string]*ekstypes.Cluster // nil value: DescribeCluster is denied
	order        []string
	versions     []ekstypes.ClusterVersionInformation
	versionsErr  error
	versionsIn   []string
	nodegroups   map[string][]ekstypes.Nodegroup
	profiles     map[string][]ekstypes.FargateProfile
	nodegroupErr error
}

var _ eksAPI = (*fakeEKS)(nil)

func (f *fakeEKS) ListClusters(context.Context, *eks.ListClustersInput, ...func(*eks.Options)) (*eks.ListClustersOutput, error) {
	return &eks.ListClustersOutput{Clusters: f.order}, nil
}

func (f *fakeEKS) DescribeCluster(_ context.Context, in *eks.DescribeClusterInput, _ ...func(*eks.Options)) (*eks.DescribeClusterOutput, error) {
	c := f.clusters[*in.Name]
	if c == nil {
		return nil, errDenied
	}
	return &eks.DescribeClusterOutput{Cluster: c}, nil
}

func (f *fakeEKS) DescribeClusterVersions(_ context.Context, in *eks.DescribeClusterVersionsInput, _ ...func(*eks.Options)) (*eks.DescribeClusterVersionsOutput, error) {
	f.versionsIn = in.ClusterVersions
	if f.versionsErr != nil {
		return nil, f.versionsErr
	}
	return &eks.DescribeClusterVersionsOutput{ClusterVersions: f.versions}, nil
}

func (f *fakeEKS) ListNodegroups(_ context.Context, in *eks.ListNodegroupsInput, _ ...func(*eks.Options)) (*eks.ListNodegroupsOutput, error) {
	if f.nodegroupErr != nil {
		return nil, f.nodegroupErr
	}
	out := &eks.ListNodegroupsOutput{}
	for _, n := range f.nodegroups[*in.ClusterName] {
		out.Nodegroups = append(out.Nodegroups, *n.NodegroupName)
	}
	return out, nil
}

func (f *fakeEKS) DescribeNodegroup(_ context.Context, in *eks.DescribeNodegroupInput, _ ...func(*eks.Options)) (*eks.DescribeNodegroupOutput, error) {
	for i, n := range f.nodegroups[*in.ClusterName] {
		if *n.NodegroupName == *in.NodegroupName {
			return &eks.DescribeNodegroupOutput{Nodegroup: &f.nodegroups[*in.ClusterName][i]}, nil
		}
	}
	return nil, errDenied
}

func (f *fakeEKS) ListFargateProfiles(_ context.Context, in *eks.ListFargateProfilesInput, _ ...func(*eks.Options)) (*eks.ListFargateProfilesOutput, error) {
	out := &eks.ListFargateProfilesOutput{}
	for _, p := range f.profiles[*in.ClusterName] {
		out.FargateProfileNames = append(out.FargateProfileNames, *p.FargateProfileName)
	}
	return out, nil
}

func (f *fakeEKS) DescribeFargateProfile(_ context.Context, in *eks.DescribeFargateProfileInput, _ ...func(*eks.Options)) (*eks.DescribeFargateProfileOutput, error) {
	for i, p := range f.profiles[*in.ClusterName] {
		if *p.FargateProfileName == *in.FargateProfileName && p.FargateProfileArn != nil {
			return &eks.DescribeFargateProfileOutput{FargateProfile: &f.profiles[*in.ClusterName][i]}, nil
		}
	}
	return nil, errDenied
}

func eksCluster(name, version string) *ekstypes.Cluster {
	return &ekstypes.Cluster{
		Name: awssdk.String(name), Version: awssdk.String(version), Status: ekstypes.ClusterStatusActive,
		Arn:                  awssdk.String("arn:aws:eks:eu-central-1:123456789012:cluster/" + name),
		Endpoint:             awssdk.String("https://ENDPOINT-DO-NOT-STORE.gr7.eu-central-1.eks.amazonaws.com"),
		CertificateAuthority: &ekstypes.Certificate{Data: awssdk.String("CERT-DATA-DO-NOT-STORE")},
		RoleArn:              awssdk.String("arn:aws:iam::123456789012:role/ROLE-DO-NOT-STORE"),
		UpgradePolicy:        &ekstypes.UpgradePolicyResponse{SupportType: ekstypes.SupportTypeExtended},
		Tags:                 map[string]string{"Environment": "prod", "secret-tag": "TAG-DO-NOT-STORE"},
	}
}

func eksFixture() *fakeEKS {
	f := &fakeEKS{
		order: []string{"current", "old", "ancient", "big", "starting", "denied", "auto"},
		clusters: map[string]*ekstypes.Cluster{
			"current": eksCluster("current", "1.34"), "old": eksCluster("old", "1.31"), "ancient": eksCluster("ancient", "1.27"),
			"big": eksCluster("big", "1.34"), "starting": eksCluster("starting", "1.34"), "auto": eksCluster("auto", "1.34"),
		},
		versions: []ekstypes.ClusterVersionInformation{
			{ClusterVersion: awssdk.String("1.34"), VersionStatus: ekstypes.VersionStatusStandardSupport},
			{ClusterVersion: awssdk.String("1.31"), VersionStatus: ekstypes.VersionStatusExtendedSupport},
			{ClusterVersion: awssdk.String("1.27"), VersionStatus: ekstypes.VersionStatusUnsupported},
		},
		nodegroups: map[string][]ekstypes.Nodegroup{"current": {
			{NodegroupName: awssdk.String("workers"), NodegroupArn: awssdk.String("arn:aws:eks:eu-central-1:123456789012:nodegroup/current/workers/aaaa-1111"),
				InstanceTypes: []string{"m6a.large", "m6a.xlarge"}, CapacityType: ekstypes.CapacityTypesOnDemand, Status: ekstypes.NodegroupStatusActive,
				DiskSize:      awssdk.Int32(50),
				ScalingConfig: &ekstypes.NodegroupScalingConfig{DesiredSize: awssdk.Int32(3), MinSize: awssdk.Int32(1), MaxSize: awssdk.Int32(6)},
				Resources:     &ekstypes.NodegroupResources{AutoScalingGroups: []ekstypes.AutoScalingGroup{{Name: awssdk.String("eks-workers-asg-1")}}},
				Labels:        map[string]string{"label": "LABEL-DO-NOT-STORE"}, Tags: map[string]string{"Team": "core", "x": "TAG-DO-NOT-STORE"}},
			{NodegroupName: awssdk.String("hidden")}, // DescribeNodegroup finds it but it has no details
		}},
		profiles: map[string][]ekstypes.FargateProfile{"current": {
			{FargateProfileName: awssdk.String("batch"), FargateProfileArn: awssdk.String("arn:aws:eks:eu-central-1:123456789012:fargateprofile/current/batch/bbbb-2222"),
				Status: ekstypes.FargateProfileStatusActive, PodExecutionRoleArn: awssdk.String("arn:aws:iam::123456789012:role/ROLE-DO-NOT-STORE")},
			{FargateProfileName: awssdk.String("nodetails")}, // DescribeFargateProfile is denied
		}},
	}
	f.clusters["big"].ControlPlaneScalingConfig = &ekstypes.ControlPlaneScalingConfig{Tier: ekstypes.ProvisionedControlPlaneTierTierXl}
	f.clusters["starting"].Status = ekstypes.ClusterStatusCreating
	f.clusters["auto"].ComputeConfig = &ekstypes.ComputeConfigResponse{Enabled: awssdk.Bool(true)}
	f.clusters["auto"].ControlPlaneScalingConfig = &ekstypes.ControlPlaneScalingConfig{Tier: ekstypes.ProvisionedControlPlaneTierStandard}
	return f
}

func TestEKSClusterFeeAndExtendedSupport(t *testing.T) {
	te := newTestEnv(t)
	f := eksFixture()
	rs, err := runEKS(context.Background(), te.env, f)
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, rs)
	mustNotContain(t, rs, "DO-NOT-STORE", "secret-tag")
	arn := func(n string) string { return "arn:aws:eks:eu-central-1:123456789012:cluster/" + n }

	// Standard support: 1 x $0.10/h x 730 h = $73.00.
	cur := byID(t, rs, arn("current"))
	if monthly(t, cur) != 73_000_000 || len(cur.Lines) != 1 {
		t.Errorf("standard cluster: %+v", cur.Lines)
	}
	if l := cur.Lines[0]; l.Formula != "1 x $0.10/h x 730 h" || l.Hours != 730 || l.Basis != model.BasisList || l.Note != "" {
		t.Errorf("line: %+v", l)
	}
	if cur.Category != model.Containers || cur.Kind != "aws.eks.cluster" || cur.Attrs["version_support"] != "standard" ||
		cur.Attrs["kubernetes_version"] != "1.34" || cur.Tags["Environment"] != "prod" || len(cur.Tags) != 1 {
		t.Errorf("cluster: %+v", cur)
	}

	// Extended support: $0.10 + $0.50 surcharge = $0.60/h x 730 h = $438.00 (73.00 + 365.00).
	old := byID(t, rs, arn("old"))
	if monthly(t, old) != 438_000_000 || len(old.Lines) != 2 {
		t.Fatalf("extended cluster: %+v", old.Lines)
	}
	if old.Lines[0].Amount != 73_000_000 || old.Lines[1].Amount != 365_000_000 || old.Lines[1].Component != "Extended support surcharge" {
		t.Errorf("extended lines: %+v", old.Lines)
	}
	if old.Attrs["version_support"] != "extended" {
		t.Errorf("attrs %v", old.Attrs)
	}

	// A version AWS reports as unsupported: fee depends on a state we do not know, so no number.
	anc := byID(t, rs, arn("ancient"))
	if len(anc.Lines) != 0 || !strings.Contains(anc.NotPricedReason, "1.27") || anc.Attrs["version_support"] != "unknown" {
		t.Errorf("unsupported version: %+v", anc)
	}
	if big := byID(t, rs, arn("big")); len(big.Lines) != 0 || !strings.Contains(big.NotPricedReason, "tier-xl") {
		t.Errorf("provisioned control plane: %+v", big)
	}
	if st := byID(t, rs, arn("starting")); len(st.Lines) != 0 || !strings.Contains(st.NotPricedReason, "CREATING") {
		t.Errorf("creating cluster: %+v", st)
	}
	auto := byID(t, rs, arn("auto"))
	if monthly(t, auto) != 73_000_000 || !strings.Contains(auto.Lines[0].Note, "Auto Mode") || auto.Attrs["auto_mode"] != "true" {
		t.Errorf("auto mode cluster: %+v", auto)
	}

	// The denied cluster is missing and recorded as a gap, without the raw error text.
	for _, r := range rs {
		if r.Name == "denied" {
			t.Error("denied cluster must not be listed")
		}
	}
	if !hasGap(te.gaps, "eu-central-1 / eks", model.GapDenied) {
		t.Errorf("gaps: %+v", te.gaps)
	}
	mustNotContain(t, te.gaps, "arn:aws:iam", "not authorized")

	// Versions are asked once, for the versions in use only.
	if strings.Join(f.versionsIn, ",") != "1.27,1.31,1.34" {
		t.Errorf("versions asked: %v", f.versionsIn)
	}
	if n := te.price.count("AmazonEKS"); n != 2 {
		t.Errorf("want one standard and one extended lookup, got %d", n)
	}
}

func TestEKSNodeGroupsAndFargateProfiles(t *testing.T) {
	te := newTestEnv(t)
	rs, err := runEKS(context.Background(), te.env, eksFixture())
	if err != nil {
		t.Fatal(err)
	}
	clusterID := "arn:aws:eks:eu-central-1:123456789012:cluster/current"

	ng := byID(t, rs, "arn:aws:eks:eu-central-1:123456789012:nodegroup/current/workers/aaaa-1111")
	if _, _, ok := ng.Monthly(); ok {
		t.Error("a node group must have no cost of its own: its nodes are EC2 instances")
	}
	if len(ng.Lines) != 1 || ng.Lines[0].Basis != model.BasisFree || ng.Lines[0].Amount != 0 || !strings.Contains(ng.Lines[0].Note, "EC2 instances") {
		t.Errorf("node group lines: %+v", ng.Lines)
	}
	if len(ng.AttachedTo) != 1 || ng.AttachedTo[0] != clusterID {
		t.Errorf("attached to %v", ng.AttachedTo)
	}
	want := map[string]string{"cluster": "current", "autoscaling_groups": "eks-workers-asg-1", "instance_types": "m6a.large, m6a.xlarge",
		"capacity_type": "ON_DEMAND", "desired_size": "3", "min_size": "1", "max_size": "6", "disk_size_gb": "50"}
	for k, v := range want {
		if ng.Attrs[k] != v {
			t.Errorf("attr %s = %q, want %q", k, ng.Attrs[k], v)
		}
	}
	if ng.Tags["Team"] != "core" || len(ng.Tags) != 1 || ng.Kind != "aws.eks.nodegroup" {
		t.Errorf("node group: %+v", ng)
	}
	hidden := byName(t, rs, "aws.eks.nodegroup", "hidden")
	if hidden.ID != "arn:aws:eks:eu-central-1:123456789012:nodegroup/current/hidden" || len(hidden.Lines) != 1 {
		t.Errorf("node group without details: %+v", hidden)
	}

	fp := byID(t, rs, "arn:aws:eks:eu-central-1:123456789012:fargateprofile/current/batch/bbbb-2222")
	if len(fp.Lines) != 0 || fp.NotPricedReason == "" || fp.State != "ACTIVE" || fp.AttachedTo[0] != clusterID {
		t.Errorf("fargate profile: %+v", fp)
	}
	nd := byName(t, rs, "aws.eks.fargate_profile", "nodetails")
	if nd.ID != "arn:aws:eks:eu-central-1:123456789012:fargateprofile/current/nodetails" || nd.NotPricedReason == "" {
		t.Errorf("fargate profile without details: %+v", nd)
	}
	// No EC2 price is ever asked here: nodes are the ec2 collector's job.
	if te.price.count("AmazonEC2") != 0 {
		t.Error("the eks collector must not price EC2 instances")
	}
}

func TestEKSSupportStateUnknown(t *testing.T) {
	t.Run("versions call fails", func(t *testing.T) {
		te := newTestEnv(t)
		f := eksFixture()
		f.versionsErr = errDenied
		rs, err := runEKS(context.Background(), te.env, f)
		if err != nil {
			t.Fatal(err)
		}
		checkInvariants(t, rs)
		for _, r := range rs {
			if r.Kind == "aws.eks.cluster" && len(r.Lines) != 0 {
				t.Errorf("%s priced although the support state is unknown", r.Name)
			}
		}
		if !hasGap(te.gaps, "eu-central-1 / eks", model.GapDenied) || len(te.price.queries) != 0 {
			t.Errorf("gaps %+v, queries %d", te.gaps, len(te.price.queries))
		}
	})
	t.Run("conflicting answers for one version", func(t *testing.T) {
		te := newTestEnv(t)
		f := eksFixture()
		f.versions = append(f.versions, ekstypes.ClusterVersionInformation{ClusterVersion: awssdk.String("1.34"), VersionStatus: ekstypes.VersionStatusExtendedSupport})
		rs, err := runEKS(context.Background(), te.env, f)
		if err != nil {
			t.Fatal(err)
		}
		if c := byName(t, rs, "aws.eks.cluster", "current"); len(c.Lines) != 0 || c.NotPricedReason == "" {
			t.Errorf("want not priced: %+v", c)
		}
	})
	t.Run("extended price missing", func(t *testing.T) {
		te := newTestEnv(t)
		delete(te.price.prices, queryKey(qEKSExtended))
		rs, err := runEKS(context.Background(), te.env, eksFixture())
		if err != nil {
			t.Fatal(err)
		}
		checkInvariants(t, rs)
		// Showing only the $0.10 part of a $0.60 cluster would understate it.
		if c := byName(t, rs, "aws.eks.cluster", "old"); len(c.Lines) != 0 || !strings.Contains(c.NotPricedReason, "extended support") {
			t.Errorf("want not priced: %+v", c)
		}
		if c := byName(t, rs, "aws.eks.cluster", "current"); len(c.Lines) != 1 {
			t.Errorf("standard cluster must still be priced: %+v", c)
		}
	})
}

func TestEKSEmptyAndErrors(t *testing.T) {
	te := newTestEnv(t)
	f := &fakeEKS{versionsErr: errors.New("must not be called")}
	rs, err := runEKS(context.Background(), te.env, f)
	if err != nil || len(rs) != 0 || len(te.gaps) != 0 || len(te.price.queries) != 0 {
		t.Fatalf("empty region: rs %v err %v gaps %v", rs, err, te.gaps)
	}

	te = newTestEnv(t)
	f = eksFixture()
	f.nodegroupErr = errDenied
	rs, err = runEKS(context.Background(), te.env, f)
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, rs)
	if !hasGap(te.gaps, "eu-central-1 / eks", model.GapDenied) {
		t.Errorf("gaps: %+v", te.gaps)
	}
	if c := byName(t, rs, "aws.eks.cluster", "current"); len(c.Lines) != 1 {
		t.Errorf("cluster must still be priced when node groups cannot be listed")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := runEKS(ctx, newTestEnv(t).env, eksFixture()); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled scan must stop with the context error, got %v", err)
	}
}
