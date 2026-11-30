package awssetup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

// The SDK modules of CloudFormation and IAM are not among this project's dependencies, so the few read calls the
// setup makes with the base profile are built here as requests of the AWS query API and signed with the SDK's
// SigV4 signer, using the credentials provider and HTTP client of the profile's configuration (as internal/aws does
// for account:ListRegions). They are reads: DescribeStacks, DescribeStackEvents and GetRole.

// queryClient sends signed query-API requests of one service.
type queryClient struct {
	cfg      awssdk.Config
	service  string // signing name: "cloudformation", "iam"
	region   string // signing region
	endpoint string // https://<host>/
	version  string // API version
}

// apiError is an error answer of the query API.
type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("HTTP %d %s", e.Status, e.Code)
	}
	return fmt.Sprintf("HTTP %d %s: %s", e.Status, e.Code, e.Message)
}

// call sends one action and decodes the XML answer into out.
func (q queryClient) call(ctx context.Context, action string, params url.Values, out any) error {
	if q.cfg.Credentials == nil {
		return errors.New("no credentials provider")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	creds, err := q.cfg.Credentials.Retrieve(ctx)
	if err != nil {
		return fmt.Errorf("retrieve credentials: %w", err)
	}
	form := url.Values{}
	for k, v := range params {
		form[k] = v
	}
	form.Set("Action", action)
	form.Set("Version", q.version)
	body := form.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, q.endpoint, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	sum := sha256.Sum256([]byte(body))
	if err := v4.NewSigner().SignHTTP(ctx, creds, req, hex.EncodeToString(sum[:]), q.service, q.region, time.Now()); err != nil {
		return fmt.Errorf("sign %s:%s: %w", q.service, action, err)
	}
	var client awssdk.HTTPClient = http.DefaultClient
	if q.cfg.HTTPClient != nil {
		client = q.cfg.HTTPClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%s:%s: %w", q.service, action, err)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	resp.Body.Close()
	if err != nil {
		return fmt.Errorf("%s:%s: %w", q.service, action, err)
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Code    string `xml:"Error>Code"`
			Message string `xml:"Error>Message"`
		}
		_ = xml.Unmarshal(data, &e)
		return &apiError{Status: resp.StatusCode, Code: e.Code, Message: clip(e.Message, 300)}
	}
	if err := xml.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%s:%s: unreadable answer: %w", q.service, action, err)
	}
	return nil
}

// cfnClient is the StackAPI over the query API of CloudFormation in one region.
type cfnClient struct{ q queryClient }

func newCFN(cfg awssdk.Config, region string) cfnClient {
	return cfnClient{queryClient{cfg: cfg, service: "cloudformation", region: region,
		endpoint: "https://cloudformation." + region + ".amazonaws.com/", version: "2010-05-15"}}
}

func notFound(err error) bool {
	var e *apiError
	return errors.As(err, &e) && e.Code == "ValidationError" && strings.Contains(e.Message, "does not exist")
}

func (c cfnClient) DescribeStack(ctx context.Context, name string) (Stack, error) {
	var out struct {
		Stacks []struct {
			StackStatus       string `xml:"StackStatus"`
			StackStatusReason string `xml:"StackStatusReason"`
			Parameters        []struct {
				Key   string `xml:"ParameterKey"`
				Value string `xml:"ParameterValue"`
			} `xml:"Parameters>member"`
			Outputs []struct {
				Key   string `xml:"OutputKey"`
				Value string `xml:"OutputValue"`
			} `xml:"Outputs>member"`
		} `xml:"DescribeStacksResult>Stacks>member"`
	}
	err := c.q.call(ctx, "DescribeStacks", url.Values{"StackName": {name}}, &out)
	if notFound(err) {
		return Stack{}, ErrStackNotFound
	}
	if err != nil {
		return Stack{}, err
	}
	if len(out.Stacks) == 0 {
		return Stack{}, ErrStackNotFound
	}
	s := out.Stacks[0]
	st := Stack{Status: s.StackStatus, StatusReason: s.StackStatusReason, Parameters: map[string]string{}, Outputs: map[string]string{}}
	for _, p := range s.Parameters {
		st.Parameters[p.Key] = p.Value
	}
	for _, o := range s.Outputs {
		st.Outputs[o.Key] = o.Value
	}
	return st, nil
}

func (c cfnClient) StackEvents(ctx context.Context, name string) ([]StackEvent, error) {
	var out struct {
		Events []struct {
			Timestamp    time.Time `xml:"Timestamp"`
			LogicalID    string    `xml:"LogicalResourceId"`
			ResourceType string    `xml:"ResourceType"`
			Status       string    `xml:"ResourceStatus"`
			Reason       string    `xml:"ResourceStatusReason"`
		} `xml:"DescribeStackEventsResult>StackEvents>member"`
	}
	if err := c.q.call(ctx, "DescribeStackEvents", url.Values{"StackName": {name}}, &out); err != nil {
		return nil, err
	}
	evs := make([]StackEvent, 0, len(out.Events))
	for _, e := range out.Events {
		evs = append(evs, StackEvent{Time: e.Timestamp, LogicalID: e.LogicalID, ResourceType: e.ResourceType, Status: e.Status, Reason: e.Reason})
	}
	return evs, nil
}

// iamGetRoleARN returns the ARN of a role, with its path, through iam:GetRole (global endpoint, signed for
// us-east-1).
func iamGetRoleARN(ctx context.Context, cfg awssdk.Config, roleName string) (string, error) {
	q := queryClient{cfg: cfg, service: "iam", region: "us-east-1", endpoint: "https://iam.amazonaws.com/", version: "2010-05-08"}
	var out struct {
		Arn string `xml:"GetRoleResult>Role>Arn"`
	}
	if err := q.call(ctx, "GetRole", url.Values{"RoleName": {roleName}}, &out); err != nil {
		return "", err
	}
	if out.Arn == "" {
		return "", errors.New("iam:GetRole returned no ARN")
	}
	return out.Arn, nil
}
