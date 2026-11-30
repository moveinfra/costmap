package aws

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/model"
)

type taggedItem struct {
	arn  string
	tags map[string]string
}

func fakeTagged(items []taggedItem, err error) func(context.Context, *collect.Env, func(string, map[string]string) bool) error {
	return func(_ context.Context, _ *collect.Env, each func(string, map[string]string) bool) error {
		for _, it := range items {
			if !each(it.arn, it.tags) {
				break
			}
		}
		return err
	}
}

func TestParseARN(t *testing.T) {
	tests := []struct {
		arn  string
		want arnParts
		ok   bool
	}{
		{"arn:aws:kafka:eu-central-1:123456789012:cluster/demo/abc-1", arnParts{"aws", "kafka", "eu-central-1", "123456789012", "cluster", "demo/abc-1"}, true},
		{"arn:aws:rds:eu-central-1:123456789012:pg:default.postgres16", arnParts{"aws", "rds", "eu-central-1", "123456789012", "pg", "default.postgres16"}, true},
		{"arn:aws:s3:::example-bucket", arnParts{"aws", "s3", "", "", "", "example-bucket"}, true},
		{"arn:aws:iam::123456789012:root", arnParts{"aws", "iam", "", "123456789012", "", "root"}, true},
		{"arn:aws:sns:eu-west-1:123456789012:topic-name", arnParts{"aws", "sns", "eu-west-1", "123456789012", "", "topic-name"}, true},
		{"arn:aws:x:eu-west-1:123456789012:trailing/", arnParts{"aws", "x", "eu-west-1", "123456789012", "", "trailing/"}, true},
		{"not-an-arn", arnParts{}, false},
		{"arn:aws:ec2:eu-west-1:123456789012", arnParts{}, false},
		{"arn:aws::eu-west-1:123456789012:thing", arnParts{}, false},
		{"", arnParts{}, false},
	}
	for _, tc := range tests {
		got, ok := parseARN(tc.arn)
		if ok != tc.ok || got != tc.want {
			t.Errorf("parseARN(%q) = %+v, %v; want %+v, %v", tc.arn, got, ok, tc.want, tc.ok)
		}
	}
}

func TestCoveredTypes(t *testing.T) {
	got := coveredTypes([]collect.Collector{
		{Name: "ebs"}, {Name: "ebs-snapshots"}, {Name: "efs"}, {Name: "opensearch"}, {Name: "load-balancers"},
		{Name: " SQS "}, {Name: ""}, {Name: "something-new"},
	})
	want := coverage{
		"ec2":                  {"volume": true, "snapshot": true, "image": true},
		"elasticfilesystem":    {"file-system": true},
		"es":                   {"domain": true},
		"elasticloadbalancing": {"loadbalancer": true},
		"sqs":                  {anyType: true},
		"something-new":        {anyType: true}, // a collector that is not in the table covers its whole service
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if !got.has("ec2", "volume") || got.has("ec2", "instance") || got.has("ec2", "dedicated-host") {
		t.Errorf("ec2 coverage must be per resource type: %v", got["ec2"])
	}
	if !got.has("sqs", "") || !got.has("something-new", "whatever") || got.has("kafka", "cluster") {
		t.Errorf("whole-service coverage is wrong: %v", got)
	}
	if !got.knows("ec2") || got.knows("kafka") {
		t.Errorf("knows is wrong: %v", got)
	}
}

func TestARNType(t *testing.T) {
	for arn, want := range map[string]string{
		"arn:aws:dynamodb:eu-west-1:123456789012:table/orders":                              "table",
		"arn:aws:dynamodb:eu-west-1:123456789012:table/orders/backup/01234567890123-abcdef": "table/backup",
		"arn:aws:dynamodb:eu-west-1:123456789012:table/orders/index/by-date":                "table/index",
		"arn:aws:dynamodb:eu-west-1:123456789012:table/orders/stream/2026-01-01T00:00:00":   "table/stream",
		"arn:aws:dynamodb:eu-west-1:123456789012:table/orders/":                             "table",
		"arn:aws:ec2:eu-west-1:123456789012:instance/i-0123456789abcdef0":                   "instance",
		"arn:aws:elasticloadbalancing:eu-west-1:123456789012:loadbalancer/app/web/0123":     "loadbalancer",
		"arn:aws:rds:eu-west-1:123456789012:db-proxy:prx-0123":                              "db-proxy",
		"arn:aws:s3:::example-bucket":                                                       "",
	} {
		p, ok := parseARN(arn)
		if !ok {
			t.Fatalf("parseARN(%q) failed", arn)
		}
		if got := arnType(p); got != want {
			t.Errorf("arnType(%q) = %q, want %q", arn, got, want)
		}
	}
}

// TestCatchAllDecidesPerResourceType is the regression test for a catch-all that hid every resource of a service
// that has a collector: a tagged Dedicated Host is billed like an instance and no collector lists it.
func TestCatchAllDecidesPerResourceType(t *testing.T) {
	const pre = "arn:aws:"
	const acct = ":123456789012:"
	kept := []string{
		pre + "ec2:eu-central-1" + acct + "dedicated-host/h-0123456789abcdef0",
		pre + "ec2:eu-central-1" + acct + "capacity-reservation/cr-0123456789abcdef0",
		pre + "ec2:eu-central-1" + acct + "client-vpn-endpoint/cvpn-endpoint-0123456789abcdef0",
		pre + "ec2:eu-central-1" + acct + "ipam/ipam-0123456789abcdef0",
		pre + "rds:eu-central-1" + acct + "db-proxy:prx-0123456789abcdef0",
		pre + "rds:eu-central-1" + acct + "auto-backup:ab-0123456789abcdefghijklmnop",
		pre + "route53:::healthcheck/01234567-89ab-cdef-0123-456789abcdef",
		pre + "dynamodb:eu-central-1" + acct + "table/orders/backup/01234567890123-abcdef01",
		pre + "elasticache:eu-central-1" + acct + "snapshot:nightly",
		pre + "s3:eu-central-1" + acct + "accesspoint/reports",
		pre + "ecs:eu-central-1" + acct + "container-instance/main/0123456789abcdef0123456789abcdef",
		pre + "lambda:eu-central-1" + acct + "event-source-mapping:01234567-89ab-cdef-0123-456789abcdef",
		pre + "redshift:eu-central-1" + acct + "cluster:warehouse",
	}
	dropped := []string{
		// Listed and priced by a collector.
		pre + "ec2:eu-central-1" + acct + "instance/i-0123456789abcdef0",
		pre + "ec2:eu-central-1" + acct + "volume/vol-0123456789abcdef0",
		pre + "ec2:eu-central-1::snapshot/snap-0123456789abcdef0",
		pre + "ec2:eu-central-1::image/ami-0123456789abcdef0",
		pre + "ec2:eu-central-1" + acct + "natgateway/nat-0123456789abcdef0",
		pre + "ec2:eu-central-1" + acct + "elastic-ip/eipalloc-0123456789abcdef0",
		pre + "ec2:eu-central-1" + acct + "vpc-endpoint/vpce-0123456789abcdef0",
		pre + "ec2:eu-central-1" + acct + "vpn-connection/vpn-0123456789abcdef0",
		pre + "ec2:eu-central-1" + acct + "transit-gateway/tgw-0123456789abcdef0",
		pre + "ec2:eu-central-1" + acct + "transit-gateway-attachment/tgw-attach-0123456789abcdef0",
		pre + "autoscaling:eu-central-1" + acct + "autoScalingGroup:01234567-89ab-cdef-0123-456789abcdef:autoScalingGroupName/web",
		pre + "elasticloadbalancing:eu-central-1" + acct + "loadbalancer/app/web/0123456789abcdef",
		pre + "elasticloadbalancing:eu-central-1" + acct + "loadbalancer/classic-web",
		pre + "cloudfront:" + acct + "distribution/E0123456789ABC",
		pre + "route53:::hostedzone/Z0000000EXAMPLE",
		pre + "rds:eu-central-1" + acct + "db:orders",
		pre + "rds:eu-central-1" + acct + "cluster:orders",
		pre + "rds:eu-central-1" + acct + "snapshot:before-upgrade",
		pre + "rds:eu-central-1" + acct + "cluster-snapshot:before-upgrade",
		pre + "dynamodb:eu-central-1" + acct + "table/orders",
		pre + "elasticache:eu-central-1" + acct + "replicationgroup:sessions",
		pre + "elasticache:eu-central-1" + acct + "cluster:sessions-001",
		pre + "elasticache:eu-central-1" + acct + "serverlesscache:sessions",
		pre + "es:eu-central-1" + acct + "domain/search",
		pre + "s3:::example-bucket",
		pre + "elasticfilesystem:eu-central-1" + acct + "file-system/fs-0123456789abcdef0",
		pre + "ecr:eu-central-1" + acct + "repository/team/app",
		pre + "ecs:eu-central-1" + acct + "cluster/main",
		pre + "ecs:eu-central-1" + acct + "service/main/web",
		pre + "ecs:eu-central-1" + acct + "task/main/0123456789abcdef0123456789abcdef",
		pre + "eks:eu-central-1" + acct + "cluster/main",
		pre + "eks:eu-central-1" + acct + "nodegroup/main/workers/01234567-89ab-cdef-0123-456789abcdef",
		pre + "eks:eu-central-1" + acct + "fargateprofile/main/default/01234567-89ab-cdef-0123-456789abcdef",
		pre + "lambda:eu-central-1" + acct + "function:resize",
		pre + "logs:eu-central-1" + acct + "log-group:/aws/lambda/resize",
		pre + "kms:eu-central-1" + acct + "key/01234567-89ab-cdef-0123-456789abcdef",
		pre + "secretsmanager:eu-central-1" + acct + "secret:db-password-AbCdEf",
		pre + "sns:eu-central-1" + acct + "alerts",
		pre + "sqs:eu-central-1" + acct + "jobs",
		// Reported in a note by the reserved-instances step (added to the coverage by Scan, here by hand).
		pre + "ec2:eu-central-1" + acct + "reserved-instances/01234567-89ab-cdef-0123-456789abcdef",
		// Free by themselves.
		pre + "ec2:eu-central-1" + acct + "network-interface/eni-0123456789abcdef0",
		pre + "ec2:eu-central-1" + acct + "launch-template/lt-0123456789abcdef0",
		pre + "ec2:eu-central-1" + acct + "placement-group/pg-0123456789abcdef0",
		pre + "ec2:eu-central-1" + acct + "prefix-list/pl-0123456789abcdef0",
		pre + "ec2:eu-central-1" + acct + "vpc-peering-connection/pcx-0123456789abcdef0",
		pre + "ec2:eu-central-1" + acct + "vpc-flow-log/fl-0123456789abcdef0",
		pre + "ec2:eu-central-1" + acct + "vpc/vpc-0123456789abcdef0",
		pre + "elasticloadbalancing:eu-central-1" + acct + "targetgroup/web/0123456789abcdef",
		pre + "elasticloadbalancing:eu-central-1" + acct + "listener/app/web/0123456789abcdef/0123456789abcdef",
		pre + "rds:eu-central-1" + acct + "cluster-pg:default.aurora-postgresql16",
		pre + "elasticache:eu-central-1" + acct + "parametergroup:default.redis7",
		pre + "dynamodb:eu-central-1" + acct + "table/orders/index/by-date",
		pre + "ecs:eu-central-1" + acct + "task-definition/web:12",
		pre + "eks:eu-central-1" + acct + "addon/main/coredns/01234567-89ab-cdef-0123-456789abcdef",
		pre + "lambda:eu-central-1" + acct + "layer:shared",
		pre + "kms:eu-central-1" + acct + "alias/app",
		pre + "elasticfilesystem:eu-central-1" + acct + "access-point/fsap-0123456789abcdef0",
	}
	var items []taggedItem
	for i := 0; i < len(kept) || i < len(dropped); i++ { // interleaved, so the order cannot matter
		if i < len(dropped) {
			items = append(items, taggedItem{arn: dropped[i]})
		}
		if i < len(kept) {
			items = append(items, taggedItem{arn: kept[i]})
		}
	}
	covered := coveredTypes(collect.Collectors())
	covered.add("ec2", "reserved-instances")
	var gaps []model.Gap
	env := &collect.Env{Region: "eu-central-1", Gap: func(g model.Gap) { gaps = append(gaps, g) }}
	got, err := catchAll(covered, false, fakeTagged(items, nil))(context.Background(), env)
	if err != nil || len(gaps) != 0 {
		t.Fatalf("err %v, gaps %v", err, gaps)
	}
	var ids []string
	for _, r := range got {
		ids = append(ids, r.ID)
		p, _ := parseARN(r.ID)
		wantReason := "CostMap does not price this resource type yet."
		if p.Service == "redshift" {
			wantReason = "CostMap does not price this service yet."
		}
		if r.NotPricedReason != wantReason {
			t.Errorf("%s: reason %q, want %q", r.ID, r.NotPricedReason, wantReason)
		}
		if r.Kind != "aws.other."+p.Service || len(r.Lines) != 0 || r.Category != model.Other {
			t.Errorf("%s: not a found-not-priced row: %+v", r.ID, r)
		}
	}
	if !reflect.DeepEqual(ids, kept) {
		t.Fatalf("kept\n got %q\nwant %q", ids, kept)
	}
	for _, r := range got {
		if r.ID == kept[7] && r.Attrs["resource_type"] != "table/backup" {
			t.Errorf("backup row has resource_type %q", r.Attrs["resource_type"])
		}
	}
}

func TestCatchAll(t *testing.T) {
	items := []taggedItem{
		{"arn:aws:ec2:eu-central-1:123456789012:instance/i-0123456789abcdef0", nil},                            // covered
		{"arn:aws:kafka:eu-central-1:123456789012:cluster/demo/abc-1", map[string]string{"Name": "events"}},    // kept
		{"arn:aws:kafka:eu-central-1:123456789012:cluster/demo/abc-1", map[string]string{"Name": "duplicate"}}, // same ARN twice
		{"arn:aws:athena:eu-central-1:123456789012:workgroup/primary", nil},                                    // free default
		{"arn:aws:memorydb:eu-central-1:123456789012:parametergroup/default.memorydb-redis7", nil},             // free default
		{"arn:aws:memorydb:eu-central-1:123456789012:cluster/cache", nil},                                      // kept
		{"arn:aws:events:eu-central-1:123456789012:event-bus/default", nil},                                    // free default
		{"arn:aws:events:eu-central-1:123456789012:rule/nightly", map[string]string{"Environment": "prod"}},    // kept
		{"arn:aws:globalaccelerator::123456789012:accelerator/1234abcd-abcd-1234-abcd-1234abcdefgh", nil},      // kept, no region
		{"garbage", nil}, // skipped
		{"arn:aws:states:eu-central-1:123456789012:stateMachine:orders", nil}, // kept
	}
	covered := coverage{"ec2": {"instance": true}}
	var gaps []model.Gap
	env := &collect.Env{Region: "eu-central-1", Gap: func(g model.Gap) { gaps = append(gaps, g) }}

	got, err := catchAll(covered, false, fakeTagged(items, nil))(context.Background(), env)
	if err != nil {
		t.Fatal(err)
	}
	if len(gaps) != 0 {
		t.Fatalf("unexpected gaps %v", gaps)
	}
	var ids []string
	for _, r := range got {
		ids = append(ids, r.ID)
		if r.Provider != "aws" || r.Category != model.Other || r.NotPricedReason != "CostMap does not price this service yet." {
			t.Errorf("wrong fixed fields on %+v", r)
		}
		if len(r.Lines) != 0 {
			t.Errorf("a catch-all resource must have no cost line: %+v", r)
		}
		if _, _, ok := r.Monthly(); ok {
			t.Errorf("a catch-all resource must not have a monthly amount")
		}
	}
	wantIDs := []string{
		"arn:aws:kafka:eu-central-1:123456789012:cluster/demo/abc-1",
		"arn:aws:memorydb:eu-central-1:123456789012:cluster/cache",
		"arn:aws:events:eu-central-1:123456789012:rule/nightly",
		"arn:aws:globalaccelerator::123456789012:accelerator/1234abcd-abcd-1234-abcd-1234abcdefgh",
		"arn:aws:states:eu-central-1:123456789012:stateMachine:orders",
	}
	if !reflect.DeepEqual(ids, wantIDs) {
		t.Fatalf("got  %q\nwant %q", ids, wantIDs)
	}
	k := got[0]
	if k.Kind != "aws.other.kafka" || k.KindLabel != "Other kafka resources" || k.Name != "events" || k.Region != "eu-central-1" ||
		k.Attrs["resource_type"] != "cluster" || k.Attrs["service"] != "kafka" {
		t.Errorf("kafka row = %+v", k)
	}
	if got[1].Name != "cache" || got[2].Tags["Environment"] != "prod" || got[4].Name != "orders" {
		t.Errorf("names or tags wrong: %+v", got)
	}
	if got[3].Region != "eu-central-1" {
		t.Errorf("a resource without a region in its ARN takes the region that reported it, got %q", got[3].Region)
	}

	// In us-east-1 an ARN without region is a global resource.
	env.Region = "us-east-1"
	got, _ = catchAll(covered, false, fakeTagged(items, nil))(context.Background(), env)
	if got[3].Region != "global" {
		t.Errorf("region = %q, want global", got[3].Region)
	}

	// The global-only variant keeps nothing that has a region.
	env.Region = "global"
	got, _ = catchAll(covered, true, fakeTagged(items, nil))(context.Background(), env)
	if len(got) != 1 || got[0].Kind != "aws.other.globalaccelerator" || got[0].Region != "global" {
		t.Errorf("global-only result = %+v", got)
	}
}

func TestCatchAllLimitIsAGapNotSilence(t *testing.T) {
	var items []taggedItem
	for i := 0; i < catchAllLimit+25; i++ {
		items = append(items, taggedItem{arn: fmt.Sprintf("arn:aws:ssm:eu-west-1:123456789012:parameter/app/%d", i)})
	}
	items = append(items, taggedItem{arn: "arn:aws:kafka:eu-west-1:123456789012:cluster/demo/abc-1"})
	var gaps []model.Gap
	env := &collect.Env{Region: "eu-west-1", Gap: func(g model.Gap) { gaps = append(gaps, g) }}
	got, err := catchAll(nil, false, fakeTagged(items, nil))(context.Background(), env)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != catchAllLimit+1 {
		t.Fatalf("got %d resources, want %d", len(got), catchAllLimit+1)
	}
	if len(gaps) != 1 || gaps[0].Status != model.GapPartial || gaps[0].Scope != "eu-west-1 / other" ||
		gaps[0].Message != "25 more ssm resources exist here and are not listed (only the first 500 are shown)." {
		t.Fatalf("gaps = %+v", gaps)
	}
}

func TestCatchAllErrorIsReturned(t *testing.T) {
	boom := errors.New("boom")
	items := []taggedItem{{arn: "arn:aws:kafka:eu-west-1:123456789012:cluster/demo/abc-1"}}
	got, err := catchAll(nil, false, fakeTagged(items, boom))(context.Background(), &collect.Env{Region: "eu-west-1"})
	if !errors.Is(err, boom) || got != nil {
		t.Fatalf("got %v, %v; want nil and the error", got, err)
	}
}

func TestIgnoreListMatchesTheResearchNote(t *testing.T) {
	// docs/research/aws-inventory.md section 5.4, as "service:type".
	want := []string{
		"ec2:vpc", "ec2:subnet", "ec2:security-group", "ec2:security-group-rule", "ec2:route-table", "ec2:network-acl",
		"ec2:internet-gateway", "ec2:dhcp-options", "ec2:key-pair", "iam:role", "iam:user", "rds:pg", "rds:og",
		"rds:subgrp", "memorydb:parametergroup", "memorydb:acl", "memorydb:user", "elasticache:user",
		"elasticache:usergroup", "athena:workgroup", "athena:datacatalog", "events:event-bus",
		"scheduler:schedule-group", "xray:group", "xray:sampling-rule", "apprunner:autoscalingconfiguration",
		"s3:storage-lens", "resource-explorer-2:index", "resource-explorer-2:view",
		// Not in the note: seen live in the empty sandbox account.
		"payments:payment-instrument",
		// Not in the note: free companions of priced resources, which surface because the catch-all decides per
		// resource type. Only objects that cost nothing by themselves may be added here.
		"ec2:network-interface", "ec2:launch-template", "ec2:placement-group", "ec2:prefix-list",
		"ec2:vpc-peering-connection", "ec2:vpc-flow-log", "ec2:customer-gateway", "ec2:vpn-gateway",
		"ec2:egress-only-internet-gateway", "ec2:transit-gateway-route-table",
		"rds:cluster-pg", "rds:secgrp", "rds:es",
		"elasticache:parametergroup", "elasticache:subnetgroup", "elasticache:securitygroup",
		"elasticloadbalancing:targetgroup", "elasticloadbalancing:listener", "elasticloadbalancing:listener-rule",
		"dynamodb:table/index", "dynamodb:table/stream",
		"ecs:task-definition", "ecs:capacity-provider", "ecs:task-set",
		"eks:addon", "eks:access-entry", "eks:podidentityassociation", "eks:identityproviderconfig",
		"lambda:layer", "lambda:code-signing-config", "kms:alias", "elasticfilesystem:access-point",
		// Seen in a real account on 2026-11-30: tagged EKS pods (cost is on the nodes) and free IAM, CloudFormation and
		// SES objects.
		"eks:pod", "iam:policy", "iam:instance-profile", "iam:oidc-provider", "iam:saml-provider",
		"cloudformation:stack", "cloudformation:stackset", "ses:identity", "ses:configuration-set",
	}
	n := 0
	for _, types := range ignoredTypes {
		n += len(types)
	}
	if n != len(want) {
		t.Fatalf("ignore list has %d entries, want %d", n, len(want))
	}
	for _, w := range want {
		service, typ, _ := strings.Cut(w, ":")
		if !ignoredTypes[service][typ] {
			t.Errorf("%s is missing from the ignore list", w)
		}
	}
	// Billed types must never be on the ignore list.
	for _, w := range []string{"ec2:dedicated-host", "ec2:capacity-reservation", "ec2:client-vpn-endpoint", "ec2:ipam",
		"rds:db-proxy", "route53:healthcheck", "dynamodb:table/backup", "elasticache:snapshot"} {
		service, typ, _ := strings.Cut(w, ":")
		if ignoredTypes[service][typ] {
			t.Errorf("%s is billed and must not be ignored", w)
		}
	}
	// A type cannot be both priced by a collector and ignored.
	covered := coveredTypes(collect.Collectors())
	for service, types := range ignoredTypes {
		for typ := range types {
			if covered[service][typ] {
				t.Errorf("%s:%s is both covered by a collector and on the ignore list", service, typ)
			}
		}
	}
}

func TestRegisteredCollectorsAreMapped(t *testing.T) {
	// With the collector packages linked in (imports.go), every registered name must be in collectorCoverage,
	// otherwise the catch-all would treat the whole ARN service named like the collector as covered and nothing else.
	registered := map[string]bool{}
	for _, c := range collect.Collectors() {
		registered[c.Name] = true
		if _, ok := collectorCoverage[c.Name]; !ok {
			t.Errorf("collector %q is not in collectorCoverage (catchall.go): add the ARN services and resource types it lists", c.Name)
		}
	}
	for name, services := range collectorCoverage {
		if !registered[name] {
			t.Errorf("collectorCoverage names %q, which no collector package registers", name)
		}
		if len(services) == 0 {
			t.Errorf("collector %q maps to no service", name)
		}
		for service, types := range services {
			if len(types) == 0 {
				t.Errorf("collector %q lists no resource type of %s", name, service)
			}
		}
	}
}

// kindARNType says which ARN service and resource type the resources of each kind carry in their id. It mirrors the
// ids the collector packages build (collect.ARN calls and the ARNs returned by AWS).
var kindARNType = map[string][2]string{
	"aws.ec2.instance":                   {"ec2", "instance"},
	"aws.ebs.volume":                     {"ec2", "volume"},
	"aws.ebs.snapshot":                   {"ec2", "snapshot"},
	"aws.ec2.ami":                        {"ec2", "image"},
	"aws.vpc.public-ipv4":                {"ec2", "elastic-ip"}, // an address without allocation has a made-up id that the Tagging API never returns
	"aws.vpc.nat-gateway":                {"ec2", "natgateway"},
	"aws.vpc.endpoint":                   {"ec2", "vpc-endpoint"},
	"aws.vpc.vpn-connection":             {"ec2", "vpn-connection"},
	"aws.vpc.transit-gateway":            {"ec2", "transit-gateway"},
	"aws.vpc.transit-gateway-attachment": {"ec2", "transit-gateway-attachment"},
	"aws.elb.alb":                        {"elasticloadbalancing", "loadbalancer"},
	"aws.elb.nlb":                        {"elasticloadbalancing", "loadbalancer"},
	"aws.elb.gwlb":                       {"elasticloadbalancing", "loadbalancer"},
	"aws.elb.classic":                    {"elasticloadbalancing", "loadbalancer"},
	"aws.elb.other":                      {"elasticloadbalancing", "loadbalancer"},
	"aws.cloudfront.distribution":        {"cloudfront", "distribution"},
	"aws.route53.hosted-zone":            {"route53", "hostedzone"},
	"aws.rds.instance":                   {"rds", "db"},
	"aws.docdb.instance":                 {"rds", "db"},
	"aws.neptune.instance":               {"rds", "db"},
	"aws.rds.cluster":                    {"rds", "cluster"},
	"aws.docdb.cluster":                  {"rds", "cluster"},
	"aws.neptune.cluster":                {"rds", "cluster"},
	"aws.rds.snapshot":                   {"rds", "snapshot"},
	"aws.rds.cluster_snapshot":           {"rds", "cluster-snapshot"},
	"aws.dynamodb.table":                 {"dynamodb", "table"},
	"aws.elasticache.replication_group":  {"elasticache", "replicationgroup"},
	"aws.elasticache.cluster":            {"elasticache", "cluster"},
	"aws.elasticache.serverless_cache":   {"elasticache", "serverlesscache"},
	"aws.opensearch.domain":              {"es", "domain"},
	"aws.s3.bucket":                      {"s3", ""},
	"aws.efs.filesystem":                 {"elasticfilesystem", "file-system"},
	"aws.ecr.repository":                 {"ecr", "repository"},
	"aws.ecs.cluster":                    {"ecs", "cluster"},
	"aws.ecs.service":                    {"ecs", "service"},
	"aws.ecs.task":                       {"ecs", "task"},
	"aws.eks.cluster":                    {"eks", "cluster"},
	"aws.eks.nodegroup":                  {"eks", "nodegroup"},
	"aws.eks.fargate_profile":            {"eks", "fargateprofile"},
	"aws.lambda.function":                {"lambda", "function"},
	"aws.logs.group":                     {"logs", "log-group"},
	"aws.kms.key":                        {"kms", "key"},
	"aws.secretsmanager.secret":          {"secretsmanager", "secret"},
	"aws.sns.topic":                      {"sns", ""},
	"aws.sqs.queue":                      {"sqs", ""},
}

// TestCollectorKindsAreCovered reads the kinds that the collector packages emit from their source and checks that
// each one maps to a resource type the catch-all treats as covered. A new kind without an entry would be listed a
// second time as "found, not priced" when it is tagged, and a declared type without a kind would hide resources.
func TestCollectorKindsAreCovered(t *testing.T) {
	kindLiteral := regexp.MustCompile(`"(aws\.[a-z0-9_-]+\.[a-z0-9_.-]+)"`)
	emitted := map[string]bool{}
	for _, dir := range []string{"ec2c", "netc", "datac", "miscc"} {
		files, err := os.ReadDir(filepath.Join("collect", dir))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if f.IsDir() || !strings.HasSuffix(f.Name(), ".go") || strings.HasSuffix(f.Name(), "_test.go") {
				continue
			}
			src, err := os.ReadFile(filepath.Join("collect", dir, f.Name()))
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range kindLiteral.FindAllStringSubmatch(string(src), -1) {
				emitted[m[1]] = true
			}
		}
	}
	if len(emitted) < 40 {
		t.Fatalf("found only %d kinds in the collector sources; the scan of the sources is broken", len(emitted))
	}
	covered := coveredTypes(collect.Collectors())
	used := map[[2]string]bool{}
	for kind := range emitted {
		st, ok := kindARNType[kind]
		if !ok {
			t.Errorf("kind %q is emitted by a collector but has no entry in kindARNType: declare its ARN type here and in collectorCoverage", kind)
			continue
		}
		used[st] = true
		if !covered.has(st[0], st[1]) {
			t.Errorf("kind %q has ids of type %s:%q, which collectorCoverage does not declare", kind, st[0], st[1])
		}
	}
	for kind := range kindARNType {
		if !emitted[kind] {
			t.Errorf("kindARNType lists %q, which no collector emits", kind)
		}
	}
	// Every declared type must belong to a kind that is really emitted, otherwise the catch-all hides resources that
	// nothing lists.
	for name, services := range collectorCoverage {
		for service, types := range services {
			for _, typ := range types {
				if typ == anyType {
					continue
				}
				if !used[[2]string{service, typ}] {
					t.Errorf("collector %q declares %s:%q but no emitted kind has that type", name, service, typ)
				}
			}
		}
	}
}
