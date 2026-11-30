package aws

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/model"
)

const (
	// catchAllName is the step name of the catch-all in progress events and gaps.
	catchAllName = "other"
	// catchAllLimit caps the rows one service may add in one region, so a service with thousands of tagged objects
	// cannot flood the tree. What is cut off is recorded as a gap.
	catchAllLimit = 500
	// notPricedOther is the reason shown on a catch-all resource of a service that has no collector.
	notPricedOther = "CostMap does not price this service yet."
	// notPricedType is the reason shown on a catch-all resource of a service that has a collector which does not
	// list this resource type (an EC2 Dedicated Host, an RDS Proxy, a Route 53 health check).
	notPricedType = "CostMap does not price this resource type yet."
	// catchAllNote documents the blind spot of the catch-all.
	catchAllNote = "Services and resource types that CostMap does not price are found with the Resource Groups " +
		"Tagging API, which only returns resources that have or once had a tag, and only for services that support " +
		"it. Untagged resources of those services and types are not shown."
	// anyType in a coverage list means the collector covers every resource type of the ARN service.
	anyType = "*"
)

// collectorCoverage maps a registered collector name to what it lists: ARN service name, then the resource types at
// the start of the ARN's resource part (see arnType). The names are those the collector packages register (ec2c,
// netc, datac, miscc) and the types are those of the resource ids the collectors build;
// TestRegisteredCollectorsAreMapped fails when a collector appears that is not listed here, and
// TestCollectorKindsAreCovered fails when a collector emits a kind whose type is not declared. A tagged resource of
// any other type of these services is not listed by a collector, so the catch-all shows it as "found, not priced"
// instead of hiding it. At run time a collector that is not listed covers the whole ARN service equal to its own
// name, and the scan never shows one ARN twice (finishResources).
//
// Whole services: an Auto Scaling group costs nothing, its instances are priced; SNS and SQS ARNs carry no resource
// type (a topic or queue name follows the account id) and neither service has another billed resource.
// S3 bucket ARNs carry no type either, which is the empty type here; typed S3 ARNs (access points, batch jobs) are
// not buckets.
var collectorCoverage = map[string]map[string][]string{
	"ec2":              {"ec2": {"instance"}, "autoscaling": {anyType}},
	"ebs":              {"ec2": {"volume"}},
	"ebs-snapshots":    {"ec2": {"snapshot", "image"}},
	"public-ipv4":      {"ec2": {"elastic-ip"}},
	"nat-gateway":      {"ec2": {"natgateway"}},
	"vpc-endpoints":    {"ec2": {"vpc-endpoint"}},
	"vpn-connections":  {"ec2": {"vpn-connection"}},
	"transit-gateways": {"ec2": {"transit-gateway", "transit-gateway-attachment"}},
	"load-balancers":   {"elasticloadbalancing": {"loadbalancer"}},
	"cloudfront":       {"cloudfront": {"distribution"}},
	"route53-zones":    {"route53": {"hostedzone"}},
	"rds":              {"rds": {"db", "cluster", "snapshot", "cluster-snapshot"}},
	"dynamodb":         {"dynamodb": {"table"}},
	"elasticache":      {"elasticache": {"replicationgroup", "cluster", "serverlesscache"}},
	"opensearch":       {"es": {"domain"}},
	"s3":               {"s3": {""}},
	"efs":              {"elasticfilesystem": {"file-system"}},
	"ecr":              {"ecr": {"repository"}},
	"ecs":              {"ecs": {"cluster", "service", "task"}},
	"eks":              {"eks": {"cluster", "nodegroup", "fargateprofile"}},
	"lambda":           {"lambda": {"function"}},
	"logs":             {"logs": {"log-group"}},
	"kms":              {"kms": {"key"}},
	"secretsmanager":   {"secretsmanager": {"secret"}},
	"sns":              {"sns": {anyType}},
	"sqs":              {"sqs": {anyType}},
}

// ignoredTypes are objects that cost nothing by themselves, keyed by ARN service and by resource type (see arnType).
// Without this list the catch-all floods the tree. The first group comes from docs/research/aws-inventory.md
// section 5.4 (free objects that exist in every account), plus "payments", the account's payment method, which the
// Tagging API returned in the empty sandbox account. The second group are free companions of resources that the
// collectors price; they surface now that the catch-all decides per resource type instead of per service. Anything
// that is billed, or that might be, is deliberately absent and is shown as "found, not priced".
var ignoredTypes = map[string]map[string]bool{
	"ec2": set("vpc", "subnet", "security-group", "security-group-rule", "route-table", "network-acl",
		"internet-gateway", "dhcp-options", "key-pair",
		// Free companions: a network interface (its public address is priced under public IPv4), a flow log (its
		// records are charged where they are stored), a peering connection (only its traffic is charged).
		"network-interface", "launch-template", "placement-group", "prefix-list", "vpc-peering-connection",
		"vpc-flow-log", "customer-gateway", "vpn-gateway", "egress-only-internet-gateway",
		"transit-gateway-route-table"),
	"iam":                  set("role", "user", "policy", "instance-profile", "oidc-provider", "saml-provider"),
	"rds":                  set("pg", "og", "subgrp", "cluster-pg", "secgrp", "es"),
	"memorydb":             set("parametergroup", "acl", "user"),
	"elasticache":          set("user", "usergroup", "parametergroup", "subnetgroup", "securitygroup"),
	"athena":               set("workgroup", "datacatalog"),
	"events":               set("event-bus"),
	"scheduler":            set("schedule-group"),
	"xray":                 set("group", "sampling-rule"),
	"apprunner":            set("autoscalingconfiguration"),
	"s3":                   set("storage-lens"),
	"resource-explorer-2":  set("index", "view"),
	"payments":             set("payment-instrument"),
	"elasticloadbalancing": set("targetgroup", "listener", "listener-rule"),
	"dynamodb":             set("table/index", "table/stream"),
	"ecs":                  set("task-definition", "capacity-provider", "task-set"),
	"eks": set("addon", "access-entry", "podidentityassociation", "identityproviderconfig",
		// Pods run on the node group's EC2 instances (or Fargate, priced per pod by AWS but not tagged as a
		// billable object); their cost is on the instances. Seen 2026-11-30: 253 tagged pods in one account.
		"pod"),
	"cloudformation":    set("stack", "stackset"),
	"ses":               set("identity", "configuration-set"),
	"lambda":            set("layer", "code-signing-config"),
	"kms":               set("alias"),
	"elasticfilesystem": set("access-point"),
}

func set(items ...string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, i := range items {
		m[i] = true
	}
	return m
}

// coverage says which resources the collectors of a scan list: ARN service, then resource type. The type anyType
// stands for the whole service.
type coverage map[string]map[string]bool

// add records that typ of service is listed by a collector or by a step of the provider.
func (c coverage) add(service, typ string) {
	if c[service] == nil {
		c[service] = map[string]bool{}
	}
	c[service][typ] = true
}

// knows reports whether any collector lists resources of the service.
func (c coverage) knows(service string) bool { return len(c[service]) > 0 }

// has reports whether a collector lists this resource type of the service.
func (c coverage) has(service, typ string) bool {
	return c[service][anyType] || c[service][typ]
}

// coveredTypes returns what the given collectors list.
func coveredTypes(collectors []collect.Collector) coverage {
	covered := coverage{}
	for _, c := range collectors {
		name := strings.ToLower(strings.TrimSpace(c.Name))
		if name == "" {
			continue
		}
		services, ok := collectorCoverage[name]
		if !ok {
			covered.add(name, anyType)
			continue
		}
		for service, types := range services {
			for _, t := range types {
				covered.add(service, t)
			}
		}
	}
	return covered
}

// arnParts are the fields of an ARN that the catch-all uses.
type arnParts struct {
	Partition, Service, Region, Account string
	Type                                string // resource type, empty when the resource part has none
	Name                                string // resource part without the type
}

// parseARN splits "arn:partition:service:region:account:resource".
func parseARN(arn string) (arnParts, bool) {
	f := strings.SplitN(arn, ":", 6)
	if len(f) != 6 || f[0] != "arn" || f[2] == "" || f[5] == "" {
		return arnParts{}, false
	}
	p := arnParts{Partition: f[1], Service: f[2], Region: f[3], Account: f[4], Name: f[5]}
	if i := strings.IndexAny(f[5], "/:"); i > 0 && i < len(f[5])-1 {
		p.Type, p.Name = f[5][:i], f[5][i+1:]
	}
	return p, true
}

// arnType returns the resource type the catch-all decides by. It is the type at the start of the ARN's resource
// part, except for the parts of a DynamoDB table, which share the table's prefix: "table/orders/backup/0123" is a
// "table/backup", not a "table", so a billed backup is not mistaken for the table that the collector prices.
func arnType(p arnParts) string {
	if p.Service == "dynamodb" && p.Type == "table" {
		if f := strings.Split(p.Name, "/"); len(f) >= 3 && f[1] != "" {
			return "table/" + f[1]
		}
	}
	return p.Type
}

// catchAll returns the step that lists what the collectors do not cover: every tagged resource whose (service,
// resource type) no collector lists and that is not on the ignore list. tagged walks the Tagging API in the region
// of the step. With onlyGlobal set it keeps only resources whose ARN has no region; that variant runs in us-east-1
// when us-east-1 itself is not part of the scan.
func catchAll(covered coverage, onlyGlobal bool,
	tagged func(ctx context.Context, e *collect.Env, each func(arn string, tags map[string]string) bool) error,
) func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
	return func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
		var out []model.Resource
		seen := map[string]bool{}
		kept := map[string]int{}
		dropped := map[string]int{}
		err := tagged(ctx, e, func(arn string, tags map[string]string) bool {
			p, ok := parseARN(arn)
			if !ok || seen[arn] {
				return true
			}
			seen[arn] = true
			typ := arnType(p)
			if covered.has(p.Service, typ) || ignoredTypes[p.Service][typ] {
				return true
			}
			if onlyGlobal && p.Region != "" {
				return true
			}
			if kept[p.Service] >= catchAllLimit {
				dropped[p.Service]++
				return true
			}
			kept[p.Service]++
			reason := notPricedOther
			if covered.knows(p.Service) {
				reason = notPricedType
			}
			out = append(out, otherResource(arn, p, typ, tags, e.Region, reason))
			return true
		})
		if err != nil {
			return nil, err
		}
		services := make([]string, 0, len(dropped))
		for s := range dropped {
			services = append(services, s)
		}
		sort.Strings(services)
		for _, s := range services {
			if e.Gap != nil {
				e.Gap(model.Gap{
					Scope:  e.Region + " / " + catchAllName,
					Status: model.GapPartial,
					Message: fmt.Sprintf("%d more %s resources exist here and are not listed (only the first %d are shown).",
						dropped[s], s, catchAllLimit),
				})
			}
		}
		return out, nil
	}
}

// otherResource builds the "found, not priced" row for one ARN. typ is the resource type from arnType and reason
// says why there is no price.
func otherResource(arn string, p arnParts, typ string, tags map[string]string, stepRegion, reason string) model.Resource {
	region := p.Region
	if region == "" {
		region = stepRegion
		if stepRegion == globalConfigRegion {
			region = globalRegion
		}
	}
	name := tags["Name"]
	if name == "" {
		name = p.Name
	}
	attrs := map[string]string{
		"service":  p.Service,
		"found_by": "Resource Groups Tagging API",
	}
	if typ != "" {
		attrs["resource_type"] = typ
	}
	return model.Resource{
		ID:              arn,
		Provider:        providerID,
		Category:        model.Other,
		Kind:            "aws.other." + p.Service,
		KindLabel:       "Other " + p.Service + " resources",
		Name:            name,
		Region:          region,
		Attrs:           attrs,
		Tags:            tags,
		NotPricedReason: reason,
	}
}
