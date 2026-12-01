package aws

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

type policyDoc struct {
	Version   string `json:"Version"`
	Statement []struct {
		Sid      string   `json:"Sid"`
		Effect   string   `json:"Effect"`
		Action   []string `json:"Action"`
		Resource string   `json:"Resource"`
	} `json:"Statement"`
}

func loadPolicy(t *testing.T) (policyDoc, map[string]bool, []byte) {
	t.Helper()
	return loadPolicyFile(t, "iam-policy.json")
}

// loadOptionalPolicy reads docs/iam-policy-billed.json: the optional statement for the billed amounts of CostMap
// Pro (Cost Explorer), which an account needs only when "Read billed amounts from Cost Explorer" is switched on. It
// is not part of the default policy nor of the CloudFormation template.
func loadOptionalPolicy(t *testing.T) (policyDoc, map[string]bool, []byte) {
	t.Helper()
	return loadPolicyFile(t, "iam-policy-billed.json")
}

func loadPolicyFile(t *testing.T, name string) (policyDoc, map[string]bool, []byte) {
	t.Helper()
	raw, err := os.ReadFile("../../docs/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var doc policyDoc
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("docs/%s: %v", name, err)
	}
	actions := map[string]bool{}
	for _, s := range doc.Statement {
		for _, a := range s.Action {
			if actions[a] {
				t.Errorf("action %s is listed twice", a)
			}
			actions[a] = true
		}
	}
	return doc, actions, raw
}

func TestPolicyIsReadOnly(t *testing.T) {
	doc, actions, raw := loadPolicy(t)
	checkReadOnly(t, doc, actions, raw, false)
}

func TestOptionalPolicyIsReadOnly(t *testing.T) {
	doc, actions, raw := loadOptionalPolicy(t)
	checkReadOnly(t, doc, actions, raw, true)
	if len(doc.Statement) != 1 || doc.Statement[0].Sid != "CostMapBilledAmounts" || len(actions) != 1 || !actions["ce:GetCostAndUsage"] {
		t.Errorf("docs/iam-policy-billed.json is the one optional statement CostMapBilledAmounts with ce:GetCostAndUsage: %+v", doc)
	}
}

// checkReadOnly checks a policy document: exact read actions only, nothing paid or with side effects, within the
// size of a managed policy. billed allows the one paid read of the optional statement, ce:GetCostAndUsage.
func checkReadOnly(t *testing.T, doc policyDoc, actions map[string]bool, raw []byte, billed bool) {
	t.Helper()
	if doc.Version != "2012-10-17" || len(doc.Statement) == 0 {
		t.Fatalf("unexpected policy header")
	}
	for _, s := range doc.Statement {
		if s.Effect != "Allow" || s.Resource != "*" || s.Sid == "" || len(s.Action) == 0 {
			t.Errorf("statement %q is malformed", s.Sid)
		}
	}
	readVerbs := []string{"Describe", "List", "Get", "BatchGet", "View"}
	for a := range actions {
		service, name, ok := strings.Cut(a, ":")
		if !ok || service == "" || strings.ContainsAny(a, "*?") {
			t.Errorf("action %q must be one exact action", a)
			continue
		}
		read := false
		for _, v := range readVerbs {
			if strings.HasPrefix(name, v) {
				read = true
			}
		}
		if !read {
			t.Errorf("action %q is not a List, Describe or Get call", a)
		}
	}
	// Calls CostMap must never be able to make with this policy: paid ones, ones with side effects, and reads of
	// customer data.
	for _, a := range []string{
		"ce:GetCostAndUsage", "ce:GetCostAndUsageWithResources", "ce:GetDimensionValues", "cloudwatch:GetMetricData",
		"cloudwatch:GetMetricWidgetImage", "resource-explorer-2:Search", "s3:GetObject", "s3:ListBucket",
		"dynamodb:Scan", "dynamodb:Query", "dynamodb:GetItem", "logs:GetLogEvents", "logs:FilterLogEvents",
		"secretsmanager:GetSecretValue", "ssm:GetParameter", "lambda:GetFunction", "ecs:DescribeTaskDefinition",
		"ec2:DescribeInstanceAttribute", "kms:Decrypt", "sqs:ReceiveMessage",
	} {
		if actions[a] && !(billed && a == "ce:GetCostAndUsage") {
			t.Errorf("the policy must not allow %s", a)
		}
	}
	for a := range actions {
		if strings.HasPrefix(a, "ce:") && !(billed && a == "ce:GetCostAndUsage") {
			t.Errorf("Cost Explorer action %s is in the policy", a)
		}
	}
	// A customer managed policy may have 6,144 characters without white space.
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		t.Fatal(err)
	}
	if compact.Len() > 6144 {
		t.Errorf("the policy has %d characters, the limit for a managed policy is 6144", compact.Len())
	}
}

func TestPolicyCoversTheCoreCalls(t *testing.T) {
	_, actions, _ := loadPolicy(t)
	// sts:GetCallerIdentity needs no permission. Everything else this package, cw and price call:
	for _, a := range []string{
		"account:ListRegions", "ec2:DescribeRegions", "ec2:DescribeReservedInstances", "tag:GetResources",
		"cloudwatch:GetMetricStatistics", "pricing:GetProducts",
	} {
		if !actions[a] {
			t.Errorf("the policy lacks %s", a)
		}
	}
}
