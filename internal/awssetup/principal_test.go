package awssetup

import (
	"net/url"
	"strings"
	"testing"
)

func TestParseCaller(t *testing.T) {
	cases := []struct {
		name, arn       string
		kind, principal string
		role            string
		sso             bool
		wantErr         string
	}{
		{name: "IAM user", arn: "arn:aws:iam::123456789012:user/alice", kind: KindUser, principal: "arn:aws:iam::123456789012:user/alice"},
		{name: "IAM user with a path", arn: "arn:aws:iam::123456789012:user/admins/ops/alice", kind: KindUser, principal: "arn:aws:iam::123456789012:user/admins/ops/alice"},
		{name: "assumed role", arn: "arn:aws:sts::123456789012:assumed-role/Admin/alice-session", kind: KindRole, role: "Admin", principal: "arn:aws:iam::123456789012:role/Admin"},
		{name: "assumed role, session with an at sign", arn: "arn:aws:sts::123456789012:assumed-role/PowerUser/alice@example.com", kind: KindRole, role: "PowerUser", principal: "arn:aws:iam::123456789012:role/PowerUser"},
		{name: "SSO role", arn: "arn:aws:sts::123456789012:assumed-role/AWSReservedSSO_AdministratorAccess_0123456789abcdef/alice@example.com", kind: KindRole,
			role: "AWSReservedSSO_AdministratorAccess_0123456789abcdef", principal: "arn:aws:iam::123456789012:role/AWSReservedSSO_AdministratorAccess_0123456789abcdef", sso: true},
		{name: "root user", arn: "arn:aws:iam::123456789012:root", wantErr: "root user"},
		{name: "federated user", arn: "arn:aws:sts::123456789012:federated-user/bob", wantErr: "federated user"},
		{name: "China partition", arn: "arn:aws-cn:iam::123456789012:user/alice", wantErr: "partition"},
		{name: "GovCloud partition", arn: "arn:aws-us-gov:sts::123456789012:assumed-role/Admin/x", wantErr: "partition"},
		{name: "not an ARN", arn: "alice", wantErr: "not an ARN"},
		{name: "short account", arn: "arn:aws:iam::12345:user/alice", wantErr: "12-digit"},
		{name: "assumed role without session", arn: "arn:aws:sts::123456789012:assumed-role/Admin", wantErr: "assumed-role"},
		{name: "user with a bad character", arn: "arn:aws:iam::123456789012:user/al ice", wantErr: "IAM user"},
		{name: "a group", arn: "arn:aws:iam::123456789012:group/admins", wantErr: "neither"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := ParseCaller(c.arn)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("err = %v, want one with %q", err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Kind != c.kind || got.Principal != c.principal || got.RoleName != c.role || got.SSO != c.sso || got.Account != "123456789012" || got.ARN != c.arn {
				t.Fatalf("got %+v", got)
			}
			if !PrincipalRE.MatchString(got.Principal) {
				t.Fatalf("principal %q does not match the template's pattern", got.Principal)
			}
		})
	}
}

func TestWithRolePath(t *testing.T) {
	sso, err := ParseCaller("arn:aws:sts::123456789012:assumed-role/AWSReservedSSO_Admin_0123abcd/alice@example.com")
	if err != nil {
		t.Fatal(err)
	}
	for _, full := range []string{
		"arn:aws:iam::123456789012:role/aws-reserved/sso.amazonaws.com/eu-west-1/AWSReservedSSO_Admin_0123abcd",
		"arn:aws:iam::123456789012:role/aws-reserved/sso.amazonaws.com/AWSReservedSSO_Admin_0123abcd",
	} {
		got, err := sso.WithRolePath(full)
		if err != nil || got.Principal != full {
			t.Fatalf("WithRolePath(%s) = %q, %v", full, got.Principal, err)
		}
	}
	plain, _ := ParseCaller("arn:aws:sts::123456789012:assumed-role/Admin/s")
	if got, err := plain.WithRolePath("arn:aws:iam::123456789012:role/Admin"); err != nil || got.Principal != "arn:aws:iam::123456789012:role/Admin" {
		t.Fatalf("role at the root: %q, %v", got.Principal, err)
	}
	if got, err := plain.WithRolePath("arn:aws:iam::123456789012:role/service-role/Admin"); err != nil || got.Principal != "arn:aws:iam::123456789012:role/service-role/Admin" {
		t.Fatalf("role with a path: %q, %v", got.Principal, err)
	}
	for _, bad := range []string{
		"arn:aws:iam::111122223333:role/Admin",      // another account
		"arn:aws:iam::123456789012:role/OtherAdmin", // another role
		"arn:aws:iam::123456789012:role/x/NotAdmin", // another role with a path
		"arn:aws:iam::123456789012:user/Admin",      // a user
		"arn:aws:iam::123456789012:role/Ad min",     // not an ARN a trust policy accepts
	} {
		if _, err := plain.WithRolePath(bad); err == nil {
			t.Errorf("WithRolePath(%s) was accepted", bad)
		}
	}
	user, _ := ParseCaller("arn:aws:iam::123456789012:user/alice")
	if _, err := user.WithRolePath("arn:aws:iam::123456789012:role/alice"); err == nil {
		t.Error("a user got a role path")
	}
}

func TestQuickCreateURL(t *testing.T) {
	principal := "arn:aws:iam::123456789012:role/aws-reserved/sso.amazonaws.com/eu-west-1/AWSReservedSSO_Admin_0123abcd"
	got := QuickCreateURL("eu-central-1", TemplateURL(1), principal)
	want := "https://console.aws.amazon.com/cloudformation/home?region=eu-central-1#/stacks/create/review?" +
		"templateURL=https%3A%2F%2Fmoveinfra-costmap-templates.s3.eu-central-1.amazonaws.com%2Fcostmap%2Faws%2Fcostmap-readonly-v1.yaml" +
		"&stackName=CostMapReadOnly" +
		"&param_TrustedPrincipalArn=arn%3Aaws%3Aiam%3A%3A123456789012%3Arole%2Faws-reserved%2Fsso.amazonaws.com%2Feu-west-1%2FAWSReservedSSO_Admin_0123abcd"
	if got != want {
		t.Fatalf("QuickCreateURL =\n%s\nwant\n%s", got, want)
	}
	// The fragment decodes back to the values; nothing in it can end the fragment's query early.
	u, err := url.Parse(got)
	if err != nil {
		t.Fatal(err)
	}
	if u.Host != "console.aws.amazon.com" || u.Query().Get("region") != "eu-central-1" {
		t.Fatalf("host %q, query %q", u.Host, u.RawQuery)
	}
	_, frag, _ := strings.Cut(u.EscapedFragment(), "?")
	q, err := url.ParseQuery(frag)
	if err != nil {
		t.Fatal(err)
	}
	if q.Get("templateURL") != TemplateURL(1) || q.Get("stackName") != StackName || q.Get("param_TrustedPrincipalArn") != principal {
		t.Fatalf("fragment decodes to %v", q)
	}
	// A user name with "+" and "=" stays exact.
	odd := "arn:aws:iam::123456789012:user/a+b=c@d"
	u2, _ := url.Parse(QuickCreateURL("us-east-1", TemplateURL(1), odd))
	_, frag2, _ := strings.Cut(u2.EscapedFragment(), "?")
	if q2, _ := url.ParseQuery(frag2); q2.Get("param_TrustedPrincipalArn") != odd {
		t.Fatalf("principal decodes to %q", q2.Get("param_TrustedPrincipalArn"))
	}
	if TemplateURL(1) != "https://moveinfra-costmap-templates.s3.eu-central-1.amazonaws.com/costmap/aws/costmap-readonly-v1.yaml" {
		t.Fatalf("TemplateURL(1) = %s", TemplateURL(1))
	}
}
