// Package awssetup creates the read-only access CostMap needs in an AWS account with as little typing as possible:
// it finds out who the user is with a "base" profile that may create IAM roles, opens the CloudFormation quick-create
// page of the published CostMap template (one IAM role that only the base principal may assume, with the policy of
// docs/iam-policy.json), watches the stack with the base profile until it is complete, and then appends a profile
// that assumes the new role to the shared AWS config file.
//
// Everything it calls with the base profile reads: sts:GetCallerIdentity, iam:GetRole (the path of the caller's
// role) and cloudformation:DescribeStacks / DescribeStackEvents. The stack itself is created by the user in the
// AWS console, never by CostMap. The one file it writes is the shared config file ($AWS_CONFIG_FILE or
// ~/.aws/config), after a backup, by appending one section; it never opens ~/.aws/credentials.
package awssetup

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Kinds of caller a base profile can stand for.
const (
	KindUser = "IAM user"
	KindRole = "IAM role"
)

// Caller is the principal behind a base profile, as sts:GetCallerIdentity names it, and the IAM ARN the trust policy
// of the CostMap role must name.
type Caller struct {
	Account string // 12 digits
	ARN     string // as STS returned it
	Kind    string // KindUser or KindRole
	// RoleName is the name of the caller's role (KindRole only). STS leaves the path of a role out of an
	// assumed-role ARN, so Principal has none until WithRolePath adds it.
	RoleName string
	// Principal is the IAM ARN of the user or the role: arn:aws:iam::<account>:user/<path><name> or
	// arn:aws:iam::<account>:role/<path><name>.
	Principal string
	// SSO is true for a role that IAM Identity Center made (AWSReservedSSO_...). Such a role lives under the path
	// aws-reserved/sso.amazonaws.com/ (sometimes with a region after it), which must be known: see WithRolePath.
	SSO bool
}

// ssoRolePrefix starts the name of every role IAM Identity Center creates for a permission set.
const ssoRolePrefix = "AWSReservedSSO_"

var (
	accountRE = regexp.MustCompile(`^[0-9]{12}$`)
	// nameRE is the character set of IAM user and role names (and of the parts of a path).
	nameRE = regexp.MustCompile(`^[A-Za-z0-9+=,.@_-]{1,128}$`)
	// PrincipalRE is what the template's parameter accepts: the ARN of an IAM user or role in the aws partition.
	PrincipalRE = regexp.MustCompile(`^arn:aws:iam::[0-9]{12}:(user|role)/[A-Za-z0-9+=,.@_/-]+$`)
)

// ParseCaller turns the ARN of sts:GetCallerIdentity into the principal the CostMap role may trust.
//
//   - arn:aws:iam::<acct>:user/<path/>name           -> the same ARN (a user ARN carries its path)
//   - arn:aws:sts::<acct>:assumed-role/<role>/<sess> -> arn:aws:iam::<acct>:role/<role>, path still unknown
//
// The root user cannot assume a role, and a federated user (sts:GetFederationToken) is no IAM principal a trust
// policy can name; both are refused, as is any partition other than aws.
func ParseCaller(arn string) (Caller, error) {
	parts := strings.SplitN(arn, ":", 6)
	if len(parts) != 6 || parts[0] != "arn" {
		return Caller{}, fmt.Errorf("%q is not an ARN", arn)
	}
	partition, service, account, resource := parts[1], parts[2], parts[4], parts[5]
	if partition != "aws" {
		return Caller{}, fmt.Errorf("the partition %q is not supported; CostMap supports the standard aws partition only", partition)
	}
	if !accountRE.MatchString(account) {
		return Caller{}, fmt.Errorf("%q has no 12-digit account id", arn)
	}
	c := Caller{Account: account, ARN: arn}
	switch {
	case service == "iam" && resource == "root":
		return Caller{}, errors.New("the base profile uses the root user, which cannot assume a role; " +
			"use a profile of an IAM user or role that may create IAM roles")
	case service == "iam" && strings.HasPrefix(resource, "user/"):
		segs := strings.Split(strings.TrimPrefix(resource, "user/"), "/")
		for _, s := range segs {
			if !nameRE.MatchString(s) {
				return Caller{}, fmt.Errorf("%q is not a valid IAM user ARN", arn)
			}
		}
		c.Kind, c.Principal = KindUser, "arn:aws:iam::"+account+":"+resource
	case service == "sts" && strings.HasPrefix(resource, "assumed-role/"):
		segs := strings.Split(strings.TrimPrefix(resource, "assumed-role/"), "/")
		if len(segs) < 2 || !nameRE.MatchString(segs[0]) {
			return Caller{}, fmt.Errorf("%q is not a valid assumed-role ARN", arn)
		}
		c.Kind, c.RoleName = KindRole, segs[0]
		c.Principal = "arn:aws:iam::" + account + ":role/" + c.RoleName
		c.SSO = strings.HasPrefix(c.RoleName, ssoRolePrefix)
	case service == "sts" && strings.HasPrefix(resource, "federated-user/"):
		return Caller{}, errors.New("the base profile is a federated user, which a trust policy cannot name; " +
			"use a profile of an IAM user or role")
	default:
		return Caller{}, fmt.Errorf("%q is neither an IAM user nor an assumed role", arn)
	}
	if !PrincipalRE.MatchString(c.Principal) {
		return Caller{}, fmt.Errorf("%q gives no valid principal", arn)
	}
	return c, nil
}

// WithRolePath returns the caller with the IAM ARN of its role as iam:GetRole gave it (roleARN), which holds the
// path: arn:aws:iam::<acct>:role/aws-reserved/sso.amazonaws.com/eu-west-1/AWSReservedSSO_Admin_0123abcd. The ARN
// must be that of the same role in the same account.
func (c Caller) WithRolePath(roleARN string) (Caller, error) {
	if c.Kind != KindRole {
		return c, errors.New("the caller is not a role")
	}
	prefix := "arn:aws:iam::" + c.Account + ":role/"
	rest, ok := strings.CutPrefix(roleARN, prefix)
	if !ok || !PrincipalRE.MatchString(roleARN) {
		return c, fmt.Errorf("iam:GetRole returned %q, which is no role of account %s", roleARN, c.Account)
	}
	if rest != c.RoleName && !strings.HasSuffix(rest, "/"+c.RoleName) {
		return c, fmt.Errorf("iam:GetRole returned %q, which is not the role %s", roleARN, c.RoleName)
	}
	c.Principal = roleARN
	return c, nil
}
