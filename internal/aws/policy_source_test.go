package aws

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const sdkServices = "github.com/aws/aws-sdk-go-v2/service/"

// iamPrefix maps the package of an AWS SDK service client to the service prefix of its IAM actions. A service the
// code starts to use must be added here; the test fails until it is.
var iamPrefix = map[string]string{
	"cloudfront":               "cloudfront",
	"cloudwatch":               "cloudwatch",
	"cloudwatchlogs":           "logs",
	"dynamodb":                 "dynamodb",
	"ec2":                      "ec2",
	"ecr":                      "ecr",
	"ecs":                      "ecs",
	"efs":                      "elasticfilesystem",
	"eks":                      "eks",
	"elasticache":              "elasticache",
	"elasticloadbalancing":     "elasticloadbalancing",
	"elasticloadbalancingv2":   "elasticloadbalancing",
	"kms":                      "kms",
	"lambda":                   "lambda",
	"opensearch":               "es",
	"pricing":                  "pricing",
	"rds":                      "rds",
	"resourcegroupstaggingapi": "tag",
	"route53":                  "route53",
	"s3":                       "s3",
	"secretsmanager":           "secretsmanager",
	"sns":                      "sns",
	"sqs":                      "sqs",
	"sts":                      "sts",
}

// amzTarget matches the X-Amz-Target value of an AWS JSON request: "AWSOrganizationsV20161128.DescribeOrganization".
var amzTarget = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*\.[A-Z][A-Za-z0-9]+$`)

// actionName holds the operations whose IAM action is not "<prefix>:<Operation>".
var actionName = map[string]string{
	"s3:ListBuckets": "s3:ListAllMyBuckets",
}

// noPermission holds the operations that need no IAM permission at all.
var noPermission = map[string]bool{
	"sts:GetCallerIdentity": true,
}

// sourceActions derives the IAM actions of the AWS operations the program can call from its source, test files
// left out. The result maps each action to one place that uses it.
func sourceActions(t *testing.T) map[string]string {
	t.Helper()
	root := filepath.Join("..", "..")
	actions := map[string]string{}
	fset := token.NewFileSet()
	files := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); path != root && (strings.HasPrefix(name, ".") || name == "bin" || name == "testdata") {
				return filepath.SkipDir
			}
			// internal/awssetup calls AWS with the user's own base profile (sts, iam:GetRole, CloudFormation
			// DescribeStacks) to set up the CostMap role; those calls are not made by the role and do not belong
			// in its policy.
			if path == filepath.Join(root, "internal", "awssetup") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		files++
		for _, problem := range actionsInFile(fset, path, nil, actions) {
			t.Error(problem)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < 50 {
		t.Fatalf("only %d Go files were read from %s", files, root)
	}
	return actions
}

// actionsInFile adds the IAM actions of the AWS operations one Go file names to actions: every
// "<service>.<Operation>Input" type and every "<service>.New<Operation>Paginator" function of an AWS SDK service
// package, wherever it stands (a call, an interface, a variable), plus a request the file signs by hand (SignHTTP
// with the service name, in a function that holds the endpoint ".../<operation>"). src is the text of the file, or
// nil to read it from disk. It returns what it could not follow.
func actionsInFile(fset *token.FileSet, path string, src any, actions map[string]string) (problems []string) {
	f, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
	if err != nil {
		return []string{err.Error()}
	}
	where := func(n ast.Node) string { return fset.Position(n.Pos()).String() }
	// The SDK service packages this file imports, by the name they have in it.
	services := map[string]string{}
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil || !strings.HasPrefix(p, sdkServices) {
			continue
		}
		svc := strings.TrimPrefix(p, sdkServices)
		if strings.Contains(svc, "/") {
			continue // .../types and other sub-packages hold no operations
		}
		name := svc
		if imp.Name != nil {
			name = imp.Name.Name
		}
		switch name {
		case "_": // a blank import (deps.go) names no operation
			continue
		case ".":
			problems = append(problems, where(imp)+": "+p+" is imported with a dot; this test cannot follow its operations")
			continue
		}
		services[name] = svc
	}
	add := func(action string, n ast.Node) {
		if noPermission[action] {
			return
		}
		if other, ok := actionName[action]; ok {
			action = other
		}
		if _, seen := actions[action]; !seen {
			actions[action] = where(n)
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			pkg, ok := x.X.(*ast.Ident)
			if !ok {
				return true
			}
			svc, ok := services[pkg.Name]
			if !ok {
				return true
			}
			name, op := x.Sel.Name, ""
			switch {
			case strings.HasSuffix(name, "Input") && len(name) > len("Input"):
				op = strings.TrimSuffix(name, "Input")
			case strings.HasPrefix(name, "New") && strings.HasSuffix(name, "Paginator") && len(name) > len("NewPaginator"):
				op = strings.TrimSuffix(strings.TrimPrefix(name, "New"), "Paginator")
			default:
				return true
			}
			prefix, ok := iamPrefix[svc]
			if !ok {
				problems = append(problems, where(x)+": the code uses the AWS service package "+strconv.Quote(svc)+", which this test has no IAM prefix for")
				return true
			}
			add(prefix+":"+op, x)
		case *ast.FuncDecl:
			if x.Body == nil {
				return true
			}
			// SignHTTP(ctx, credentials, request, payload hash, service, region, time). The operation is the last
			// element of the endpoint path (REST JSON), or, when the path is "/", the operation named in an
			// X-Amz-Target value "<Service><Version>.<Operation>" (AWS JSON 1.0 and 1.1).
			service, endpoint, target, signs := "", "", "", false
			ast.Inspect(x.Body, func(m ast.Node) bool {
				switch y := m.(type) {
				case *ast.CallExpr:
					if sel, ok := y.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "SignHTTP" {
						signs = true
						if len(y.Args) >= 5 {
							if lit, ok := y.Args[4].(*ast.BasicLit); ok && lit.Kind == token.STRING {
								service, _ = strconv.Unquote(lit.Value)
							}
						}
					}
				case *ast.BasicLit:
					if y.Kind == token.STRING {
						if s, err := strconv.Unquote(y.Value); err == nil && strings.Contains(s, ".amazonaws.com/") {
							endpoint = s
						} else if err == nil && amzTarget.MatchString(s) {
							target = s
						}
					}
				}
				return true
			})
			if !signs {
				return true
			}
			op := endpoint[strings.LastIndex(endpoint, "/")+1:]
			if op == "" && target != "" {
				op = target[strings.LastIndex(target, ".")+1:]
			}
			if service == "" || op == "" {
				problems = append(problems, where(x)+": "+x.Name.Name+" signs a request by hand, but its service name or the path of its endpoint is not a string in the function")
				return true
			}
			add(service+":"+strings.ToUpper(op[:1])+op[1:], x)
		}
		return true
	})
	return problems
}

// docs/iam-policy.json is the minimal policy: it allows the actions the code can call, and nothing else. An action
// that no code path calls must leave the policy, and an operation the code starts to call must be added to it.
//
// The one exception is docs/iam-policy-billed.json, the optional statement that the billed amounts of CostMap Pro
// need (Cost Explorer, switched on per account). Its actions are called only by the code of CostMap Pro in pro/, are
// never in the default policy, and are not called anywhere else. The public tree has no pro/, so there the optional
// actions are called by nothing.
func TestPolicyMatchesTheCallsInTheSource(t *testing.T) {
	_, policy, _ := loadPolicy(t)
	_, optional, _ := loadOptionalPolicy(t)
	used := sourceActions(t)
	_, err := os.Stat(filepath.Join("..", "..", "pro"))
	hasPro := err == nil
	for a := range optional {
		if policy[a] {
			t.Errorf("%s is in docs/iam-policy.json and in the optional docs/iam-policy-billed.json", a)
		}
		where, ok := used[a]
		switch {
		case !ok && hasPro:
			t.Errorf("docs/iam-policy-billed.json allows %s, which no code path calls", a)
		case ok && !strings.HasPrefix(filepath.ToSlash(where), "../../pro/"):
			t.Errorf("%s of the optional statement is called outside pro/ (%s)", a, where)
		}
		delete(used, a)
	}

	// The derivation finds what it is known to find: an SDK call, a paginator, both load balancer generations
	// under one prefix, a renamed action, and the request signed by hand.
	for _, a := range []string{
		"ec2:DescribeInstances", "tag:GetResources", "elasticloadbalancing:DescribeTargetHealth", "s3:ListAllMyBuckets",
		"es:DescribeDomains", "logs:DescribeLogGroups", "elasticfilesystem:DescribeFileSystems", "pricing:GetProducts",
		"cloudwatch:GetMetricStatistics", "account:ListRegions", "organizations:DescribeOrganization",
	} {
		if used[a] == "" {
			t.Errorf("the source scan did not find %s", a)
		}
	}
	for _, a := range []string{"sts:GetCallerIdentity", "s3:ListBuckets"} {
		if used[a] != "" {
			t.Errorf("%s is not an IAM action the policy can hold, but the source scan lists it (%s)", a, used[a])
		}
	}

	var unused, missing []string
	for a := range policy {
		if used[a] == "" {
			unused = append(unused, a)
		}
	}
	for a, where := range used {
		if !policy[a] {
			missing = append(missing, a+" (used at "+where+")")
		}
	}
	sort.Strings(unused)
	sort.Strings(missing)
	for _, a := range unused {
		t.Errorf("docs/iam-policy.json allows %s, which no code path calls: remove it", a)
	}
	for _, a := range missing {
		t.Errorf("docs/iam-policy.json lacks %s", a)
	}
	if len(policy) != len(used) {
		t.Errorf("the policy has %d actions, the code uses %d", len(policy), len(used))
	}
}

// The derivation itself, on a small source text with every form it must read.
func TestSourceActionsReadsEveryForm(t *testing.T) {
	const src = `package x

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	elb "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancing"
	elbv2 "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	_ "github.com/aws/aws-sdk-go-v2/service/kms"
	logs "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	other "example.com/not/aws"
)

type api interface {
	DescribeVolumes(context.Context, *ec2.DescribeVolumesInput, ...func(*ec2.Options)) (*ec2.DescribeVolumesOutput, error)
}

func calls(c *ec2.Client, l *logs.Client) {
	_ = ec2.NewDescribeInstancesPaginator(c, &ec2.DescribeInstancesInput{Filters: []ec2types.Filter{}})
	_ = &elb.DescribeTagsInput{}
	_ = &elbv2.DescribeTargetHealthInput{}
	_ = logs.NewDescribeLogGroupsPaginator(l, nil)
	_ = &s3.ListBucketsInput{}
	_ = &sts.GetCallerIdentityInput{}
	_ = other.DeleteEverythingInput{}
	var input struct{ DescribeSecretsInput int }
	_ = input.DescribeSecretsInput
}

func byHand() {
	const endpoint = "https://account.us-east-1.amazonaws.com/listRegions"
	_ = signer.SignHTTP(ctx, creds, req, hash, "account", region, now)
}

func byHandJSON() {
	const endpoint = "https://organizations.us-east-1.amazonaws.com/"
	req.Header.Set("Content-Type", "application/x-amz-json-1.1")
	req.Header.Set("X-Amz-Target", "AWSOrganizationsV20161128.DescribeOrganization")
	_ = signer.SignHTTP(ctx, creds, req, hash, "organizations", region, now)
}
`
	got := map[string]string{}
	if problems := actionsInFile(token.NewFileSet(), "x.go", src, got); len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	want := []string{
		"account:ListRegions", "ec2:DescribeInstances", "ec2:DescribeVolumes", "elasticloadbalancing:DescribeTags",
		"elasticloadbalancing:DescribeTargetHealth", "logs:DescribeLogGroups", "organizations:DescribeOrganization",
		"s3:ListAllMyBuckets",
	}
	var names []string
	for a := range got {
		names = append(names, a)
	}
	sort.Strings(names)
	if strings.Join(names, " ") != strings.Join(want, " ") {
		t.Errorf("actions = %v, want %v", names, want)
	}

	// What it cannot follow is reported, never skipped: a service without a known prefix, a dot import, and a
	// hand-signed request whose operation is not in the function.
	for name, bad := range map[string]string{
		"unknown service": `package x
import "github.com/aws/aws-sdk-go-v2/service/newservice"
var _ = newservice.ListThingsInput{}`,
		"dot import": `package x
import . "github.com/aws/aws-sdk-go-v2/service/ec2"
var _ = DescribeInstancesInput{}`,
		"hand-signed without an endpoint": `package x
func f() { _ = s.SignHTTP(ctx, creds, req, hash, name, region, now) }`,
	} {
		if problems := actionsInFile(token.NewFileSet(), "bad.go", bad, map[string]string{}); len(problems) != 1 {
			t.Errorf("%s: problems = %v, want one", name, problems)
		}
	}
	for svc, prefix := range iamPrefix {
		if prefix == "" || strings.ContainsAny(prefix, ":* ") {
			t.Errorf("IAM prefix of %s is %q", svc, prefix)
		}
	}
}
