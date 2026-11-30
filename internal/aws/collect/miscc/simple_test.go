package miscc

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	logstypes "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	kmstypes "github.com/aws/aws-sdk-go-v2/service/kms/types"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	lambdatypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	smtypes "github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	snstypes "github.com/aws/aws-sdk-go-v2/service/sns/types"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/smithy-go"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/model"
)

var errDenied = &smithy.GenericAPIError{Code: "AccessDeniedException", Message: "User arn:aws:iam::123456789012:user/x is not authorized"}

// ---- Lambda ----

type fakeLambda struct {
	pages [][]lambdatypes.FunctionConfiguration
	err   error
	calls int
}

func (f *fakeLambda) ListFunctions(_ context.Context, in *lambda.ListFunctionsInput, _ ...func(*lambda.Options)) (*lambda.ListFunctionsOutput, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	i := 0
	if in.Marker != nil {
		i = int((*in.Marker)[0] - '0')
	}
	out := &lambda.ListFunctionsOutput{Functions: f.pages[i]}
	if i+1 < len(f.pages) {
		out.NextMarker = awssdk.String(string(rune('0' + i + 1)))
	}
	return out, nil
}

func TestLambdaNeverKeepsEnvironment(t *testing.T) {
	const (
		secretValue = "s3cr3t-Zq81-do-not-store"
		secretKey   = "DB_PASSWORD_FOR_TEST"
		secretDesc  = "token=hunter2-in-description"
		secretErr   = "decrypt-failed-for-kms-payload-77"
	)
	api := &fakeLambda{pages: [][]lambdatypes.FunctionConfiguration{
		{{
			FunctionName: awssdk.String("orders-api"),
			FunctionArn:  awssdk.String("arn:aws:lambda:eu-central-1:123456789012:function:orders-api"),
			Runtime:      lambdatypes.Runtime("python3.13"),
			MemorySize:   awssdk.Int32(512),
			Timeout:      awssdk.Int32(30),
			CodeSize:     1048576,
			PackageType:  lambdatypes.PackageTypeZip,
			LastModified: awssdk.String("2026-10-01T10:00:00.000+0000"),
			Architectures: []lambdatypes.Architecture{
				lambdatypes.ArchitectureArm64,
			},
			EphemeralStorage: &lambdatypes.EphemeralStorage{Size: awssdk.Int32(512)},
			Description:      awssdk.String(secretDesc),
			Environment: &lambdatypes.EnvironmentResponse{
				Variables: map[string]string{secretKey: secretValue, "PLAIN": "also-" + secretValue},
				Error:     &lambdatypes.EnvironmentError{ErrorCode: awssdk.String("KMSAccessDenied"), Message: awssdk.String(secretErr)},
			},
		}},
		{{
			FunctionName: awssdk.String("image-fn"),
			PackageType:  lambdatypes.PackageTypeImage,
			Environment:  &lambdatypes.EnvironmentResponse{Variables: map[string]string{"API_KEY": secretValue}},
		}, {
			// No name and no ARN: cannot be identified, skipped.
			Environment: &lambdatypes.EnvironmentResponse{Variables: map[string]string{"X": secretValue}},
		}},
	}}
	te := newTestEnv(t)
	rs, err := runLambda(context.Background(), te.env, api)
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 2 || api.calls != 2 {
		t.Fatalf("got %d resources from %d calls, want 2 from 2 pages", len(rs), api.calls)
	}
	checkInvariants(t, rs)
	mustNotContain(t, rs, secretValue, secretKey, "API_KEY", secretDesc, "hunter2", secretErr, "KMSAccessDenied", "PLAIN")

	r := byName(t, rs, "aws.lambda.function", "orders-api")
	if r.NotPricedReason != "Usage-based; CostMap does not price it yet." || len(r.Lines) != 0 {
		t.Errorf("functions must be listed and not priced, got reason %q and %d lines", r.NotPricedReason, len(r.Lines))
	}
	if r.Category != model.Compute || r.Type != "python3.13" {
		t.Errorf("category %q type %q", r.Category, r.Type)
	}
	want := map[string]string{"memory_mb": "512", "timeout_seconds": "30", "architecture": "arm64",
		"ephemeral_storage_mb": "512", "package_type": "Zip", "code_size_bytes": "1048576",
		"last_modified": "2026-10-01T10:00:00.000+0000"}
	for k, v := range want {
		if r.Attrs[k] != v {
			t.Errorf("attr %s = %q, want %q", k, r.Attrs[k], v)
		}
	}
	if len(r.Attrs) != len(want) {
		t.Errorf("unexpected extra attributes: %v", r.Attrs)
	}
	img := byName(t, rs, "aws.lambda.function", "image-fn")
	if img.ID != "arn:aws:lambda:eu-central-1:123456789012:function:image-fn" || img.Type != "container image" {
		t.Errorf("image function: id %q type %q", img.ID, img.Type)
	}
	if te.price.queries != nil {
		t.Errorf("lambda must not look up prices, sent %d", len(te.price.queries))
	}
}

func TestLambdaListError(t *testing.T) {
	te := newTestEnv(t)
	rs, err := runLambda(context.Background(), te.env, &fakeLambda{err: errDenied})
	if rs != nil || !errors.Is(err, error(errDenied)) {
		t.Fatalf("want wrapped access-denied error, got %v, %v", rs, err)
	}
}

// ---- CloudWatch Logs ----

type fakeLogs struct {
	groups []logstypes.LogGroup
	err    error
}

func (f *fakeLogs) DescribeLogGroups(_ context.Context, _ *cloudwatchlogs.DescribeLogGroupsInput, _ ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.DescribeLogGroupsOutput, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &cloudwatchlogs.DescribeLogGroupsOutput{LogGroups: f.groups}, nil
}

func logGroups() []logstypes.LogGroup {
	return []logstypes.LogGroup{
		{LogGroupName: awssdk.String("/app/ten-gib"), StoredBytes: awssdk.Int64(10 << 30), LogGroupClass: logstypes.LogGroupClassStandard,
			Arn:             awssdk.String("arn:aws:logs:eu-central-1:123456789012:log-group:/app/ten-gib:*"),
			RetentionInDays: awssdk.Int32(30), CreationTime: awssdk.Int64(1700000000000)},
		{LogGroupName: awssdk.String("/app/small"), StoredBytes: awssdk.Int64(123456789),
			LogGroupArn: awssdk.String("arn:aws:logs:eu-central-1:123456789012:log-group:/app/small")},
		{LogGroupName: awssdk.String("/app/empty"), StoredBytes: awssdk.Int64(0), LogGroupClass: logstypes.LogGroupClassStandard},
		{LogGroupName: awssdk.String("/app/ia"), StoredBytes: awssdk.Int64(5 << 30), LogGroupClass: logstypes.LogGroupClassInfrequentAccess},
		{LogGroupName: awssdk.String("/app/unknown-size"), LogGroupClass: logstypes.LogGroupClassStandard},
	}
}

func TestLogGroupsStorageIsAnUpperBound(t *testing.T) {
	te := newTestEnv(t)
	rs, err := runLogs(context.Background(), te.env, &fakeLogs{groups: logGroups()})
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 5 {
		t.Fatalf("got %d resources", len(rs))
	}
	checkInvariants(t, rs)

	// 10 GiB x $0.0324 per GB-month = $0.324.
	r := byID(t, rs, "arn:aws:logs:eu-central-1:123456789012:log-group:/app/ten-gib")
	if len(r.Lines) != 1 {
		t.Fatalf("lines: %+v", r.Lines)
	}
	l := r.Lines[0]
	if l.Amount != 324000 || !l.UpperBound || l.Basis != model.BasisList || l.Quantity != 10 || l.UnitPrice != 0.0324 || l.Hours != 0 {
		t.Errorf("line: %+v", l)
	}
	if !strings.Contains(l.Note, "Ingestion") || !strings.Contains(l.Note, "not included") {
		t.Errorf("the note must say that ingestion is not included: %q", l.Note)
	}
	if _, _, ok := r.Monthly(); ok {
		t.Error("an upper bound must not count as a monthly estimate")
	}
	if up, cur := r.UpTo(); up != 324000 || cur != "USD" {
		t.Errorf("up to %d %s", up, cur)
	}
	if r.Attrs["retention_days"] != "30" || r.Attrs["stored_bytes"] != "10737418240" || r.Category != model.Other {
		t.Errorf("attrs %v category %s", r.Attrs, r.Category)
	}
	if r.Created == nil || !r.Created.Equal(time.UnixMilli(1700000000000)) {
		t.Errorf("created %v", r.Created)
	}

	// 123456789 bytes / 2^30 = 0.114978 GB; x 0.0324 = $0.003725 -> 3725 micro-dollars.
	small := byName(t, rs, "aws.logs.group", "/app/small")
	if small.Lines[0].Amount != 3725 || small.Attrs["retention_days"] != "never expires" {
		t.Errorf("small: %+v attrs %v", small.Lines[0], small.Attrs)
	}
	if empty := byName(t, rs, "aws.logs.group", "/app/empty"); len(empty.Lines) != 1 || empty.Lines[0].Amount != 0 || !empty.Lines[0].UpperBound {
		t.Errorf("empty group: %+v", empty.Lines)
	}
	if empty := byName(t, rs, "aws.logs.group", "/app/empty"); empty.ID != "arn:aws:logs:eu-central-1:123456789012:log-group:/app/empty" {
		t.Errorf("built id %q", empty.ID)
	}
	if ia := byName(t, rs, "aws.logs.group", "/app/ia"); !strings.Contains(ia.NotPricedReason, "INFREQUENT_ACCESS") {
		t.Errorf("infrequent access class must not get the standard price: %q", ia.NotPricedReason)
	}
	if u := byName(t, rs, "aws.logs.group", "/app/unknown-size"); u.NotPricedReason == "" {
		t.Error("a group without a stored size must not be priced")
	}
	if n := te.price.count("AmazonCloudWatch"); n != 1 {
		t.Errorf("the storage price must be looked up once, was %d", n)
	}
}

func TestLogGroupsWithoutPrice(t *testing.T) {
	for name, mutate := range map[string]func(*fakePricer){
		"missing":    func(f *fakePricer) { delete(f.prices, queryKey(qLogStorage)) },
		"wrong unit": func(f *fakePricer) { f.add(qLogStorage, 0.0324, "GB", "X") },
		"zero price": func(f *fakePricer) { f.add(qLogStorage, 0, "GB-Mo", "X") },
	} {
		t.Run(name, func(t *testing.T) {
			te := newTestEnv(t)
			mutate(te.price)
			rs, err := runLogs(context.Background(), te.env, &fakeLogs{groups: logGroups()[:1]})
			if err != nil {
				t.Fatal(err)
			}
			checkInvariants(t, rs)
			if rs[0].NotPricedReason == "" || len(rs[0].Lines) != 0 {
				t.Errorf("want not priced, got %+v", rs[0])
			}
		})
	}
}

// ---- KMS ----

type fakeKMS struct {
	keys     []kmstypes.KeyListEntry
	meta     map[string]*kmstypes.KeyMetadata
	aliases  []kmstypes.AliasListEntry
	aliasErr error
}

func (f *fakeKMS) ListKeys(context.Context, *kms.ListKeysInput, ...func(*kms.Options)) (*kms.ListKeysOutput, error) {
	return &kms.ListKeysOutput{Keys: f.keys}, nil
}

func (f *fakeKMS) ListAliases(context.Context, *kms.ListAliasesInput, ...func(*kms.Options)) (*kms.ListAliasesOutput, error) {
	if f.aliasErr != nil {
		return nil, f.aliasErr
	}
	return &kms.ListAliasesOutput{Aliases: f.aliases}, nil
}

func (f *fakeKMS) DescribeKey(_ context.Context, in *kms.DescribeKeyInput, _ ...func(*kms.Options)) (*kms.DescribeKeyOutput, error) {
	m, ok := f.meta[*in.KeyId]
	if !ok {
		return nil, errDenied
	}
	return &kms.DescribeKeyOutput{KeyMetadata: m}, nil
}

func kmsFixture() *fakeKMS {
	ids := []string{"11111111-aaaa", "22222222-bbbb", "33333333-cccc", "44444444-dddd", "55555555-eeee"}
	f := &fakeKMS{meta: map[string]*kmstypes.KeyMetadata{}}
	for _, id := range ids {
		f.keys = append(f.keys, kmstypes.KeyListEntry{KeyId: awssdk.String(id),
			KeyArn: awssdk.String("arn:aws:kms:eu-central-1:123456789012:key/" + id)})
	}
	const secretDesc = "kms-description-do-not-store"
	f.meta[ids[0]] = &kmstypes.KeyMetadata{KeyId: &ids[0], KeyManager: kmstypes.KeyManagerTypeCustomer, KeyState: kmstypes.KeyStateEnabled,
		KeySpec: kmstypes.KeySpecSymmetricDefault, KeyUsage: kmstypes.KeyUsageTypeEncryptDecrypt, Description: awssdk.String(secretDesc),
		MultiRegion: awssdk.Bool(false), CreationDate: awssdk.Time(time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC))}
	f.meta[ids[1]] = &kmstypes.KeyMetadata{KeyId: &ids[1], KeyManager: kmstypes.KeyManagerTypeCustomer, KeyState: kmstypes.KeyStateDisabled}
	f.meta[ids[2]] = &kmstypes.KeyMetadata{KeyId: &ids[2], KeyManager: kmstypes.KeyManagerTypeAws, KeyState: kmstypes.KeyStateEnabled}
	f.meta[ids[3]] = &kmstypes.KeyMetadata{KeyId: &ids[3], KeyManager: kmstypes.KeyManagerTypeCustomer, KeyState: kmstypes.KeyStatePendingDeletion,
		DeletionDate: awssdk.Time(time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC))}
	// ids[4] has no metadata: DescribeKey is denied by the key policy.
	f.aliases = []kmstypes.AliasListEntry{
		{AliasName: awssdk.String("alias/zeta"), TargetKeyId: &ids[0]},
		{AliasName: awssdk.String("alias/app-data"), TargetKeyId: &ids[0]},
		{AliasName: awssdk.String("alias/aws/ebs"), TargetKeyId: &ids[2]},
		{AliasName: awssdk.String("alias/aws/s3")}, // predefined alias without a key
	}
	return f
}

func TestKMSKeys(t *testing.T) {
	te := newTestEnv(t)
	rs, err := runKMS(context.Background(), te.env, kmsFixture())
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 5 {
		t.Fatalf("got %d resources", len(rs))
	}
	checkInvariants(t, rs)
	mustNotContain(t, rs, "kms-description-do-not-store")
	id := func(k string) string { return "arn:aws:kms:eu-central-1:123456789012:key/" + k }

	// One customer managed key x $1 per key-month = $1.00.
	enabled := byID(t, rs, id("11111111-aaaa"))
	if monthly(t, enabled) != 1_000_000 || enabled.Name != "alias/app-data" || enabled.ShortID != "11111111" {
		t.Errorf("enabled key: %+v", enabled)
	}
	if l := enabled.Lines[0]; l.Unit != "key-month" || l.Quantity != 1 || l.UpperBound || l.Hours != 0 || l.Formula != "1 key-month x $1.00" {
		t.Errorf("line %+v", l)
	}
	if enabled.Attrs["key_manager"] != "CUSTOMER" || enabled.State != "Enabled" || enabled.Created == nil {
		t.Errorf("attrs %v state %q", enabled.Attrs, enabled.State)
	}
	// A disabled customer managed key is still a key: the notes exclude only keys pending deletion.
	if disabled := byID(t, rs, id("22222222-bbbb")); monthly(t, disabled) != 1_000_000 {
		t.Errorf("disabled key not priced")
	}
	awsManaged := byID(t, rs, id("33333333-cccc"))
	if len(awsManaged.Lines) != 0 || !strings.Contains(awsManaged.NotPricedReason, "AWS managed key") || !strings.Contains(awsManaged.NotPricedReason, "not verified") {
		t.Errorf("AWS managed key must be shown as not priced, not as free: %+v", awsManaged)
	}
	pending := byID(t, rs, id("44444444-dddd"))
	if len(pending.Lines) != 0 || !strings.Contains(pending.NotPricedReason, "pending deletion") || pending.Attrs["deletion_date"] != "2026-12-20" {
		t.Errorf("pending deletion: %+v", pending)
	}
	denied := byID(t, rs, id("55555555-eeee"))
	if len(denied.Lines) != 0 || !strings.Contains(denied.NotPricedReason, "AccessDeniedException") {
		t.Errorf("denied key: %+v", denied)
	}
	if !hasGap(te.gaps, "eu-central-1 / kms", model.GapDenied) {
		t.Errorf("want a denied gap, got %+v", te.gaps)
	}
	mustNotContain(t, te.gaps, "arn:aws:iam", "is not authorized")
	if n := te.price.count("awskms"); n != 1 {
		t.Errorf("key price looked up %d times", n)
	}
}

func TestKMSAliasFailureAndNoPrice(t *testing.T) {
	te := newTestEnv(t)
	delete(te.price.prices, queryKey(qKMSKey))
	f := kmsFixture()
	f.aliasErr = errors.New("dial tcp: lookup failed")
	rs, err := runKMS(context.Background(), te.env, f)
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, rs)
	for _, r := range rs {
		if len(r.Lines) != 0 || r.Name != "" {
			t.Errorf("%s: want no lines and no name, got %+v", r.ID, r)
		}
	}
	if !hasGap(te.gaps, "eu-central-1 / kms", model.GapPartial) {
		t.Errorf("want a partial gap for aliases, got %+v", te.gaps)
	}
	mustNotContain(t, te.gaps, "dial tcp")
}

func TestKMSNoKeysMakesNoOtherCalls(t *testing.T) {
	te := newTestEnv(t)
	rs, err := runKMS(context.Background(), te.env, &fakeKMS{aliasErr: errors.New("must not be called")})
	if err != nil || len(rs) != 0 || len(te.gaps) != 0 || len(te.price.queries) != 0 {
		t.Fatalf("rs %v err %v gaps %v queries %v", rs, err, te.gaps, te.price.queries)
	}
}

// ---- Secrets Manager ----

type fakeSecrets struct{ list []smtypes.SecretListEntry }

func (f *fakeSecrets) ListSecrets(context.Context, *secretsmanager.ListSecretsInput, ...func(*secretsmanager.Options)) (*secretsmanager.ListSecretsOutput, error) {
	return &secretsmanager.ListSecretsOutput{SecretList: f.list}, nil
}

func TestSecrets(t *testing.T) {
	const tagSecret = "tag-value-do-not-store"
	api := &fakeSecrets{list: []smtypes.SecretListEntry{
		{Name: awssdk.String("prod/db"), ARN: awssdk.String("arn:aws:secretsmanager:eu-central-1:123456789012:secret:prod/db-AbCdEf"),
			Description:      awssdk.String("description-do-not-store"),
			LastAccessedDate: awssdk.Time(time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)),
			CreatedDate:      awssdk.Time(time.Date(2024, 5, 1, 0, 0, 0, 0, time.UTC)),
			RotationEnabled:  awssdk.Bool(true), OwningService: awssdk.String("rds"),
			Tags: []smtypes.Tag{{Key: awssdk.String("Project"), Value: awssdk.String("shop")},
				{Key: awssdk.String("password-hint"), Value: awssdk.String(tagSecret)}},
			SecretVersionsToStages: map[string][]string{"version-id-do-not-store": {"AWSCURRENT"}}},
		{Name: awssdk.String("old/key"), ARN: awssdk.String("arn:aws:secretsmanager:eu-central-1:123456789012:secret:old/key-GhIjKl"),
			DeletedDate: awssdk.Time(time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC))},
	}}
	te := newTestEnv(t)
	rs, err := runSecrets(context.Background(), te.env, api)
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, rs)
	mustNotContain(t, rs, tagSecret, "password-hint", "description-do-not-store", "version-id-do-not-store")

	// One secret x $0.40 per secret-month = $0.40.
	r := byName(t, rs, "aws.secretsmanager.secret", "prod/db")
	if monthly(t, r) != 400_000 || r.Lines[0].Formula != "1 secret-month x $0.40" || r.Lines[0].Unit != "secret-month" {
		t.Errorf("secret: %+v", r.Lines)
	}
	if r.Tags["Project"] != "shop" || len(r.Tags) != 1 || r.Attrs["last_accessed"] != "2026-11-20" || r.Attrs["rotation_enabled"] != "true" {
		t.Errorf("tags %v attrs %v", r.Tags, r.Attrs)
	}
	del := byName(t, rs, "aws.secretsmanager.secret", "old/key")
	if len(del.Lines) != 0 || !strings.Contains(del.NotPricedReason, "scheduled for deletion") {
		t.Errorf("deleted secret: %+v", del)
	}
	if _, ok := del.Attrs["last_accessed"]; ok {
		t.Error("a secret that was never read must have no last_accessed attribute")
	}
	if n := te.price.count("AWSSecretsManager"); n != 1 {
		t.Errorf("secret price looked up %d times", n)
	}
}

// The interfaces are the guard against calls that return secret material or cost money: the fakes above satisfy
// them, so a method added to an interface later breaks this file until someone looks at it.
var (
	_ secretsAPI = (*fakeSecrets)(nil)
	_ lambdaAPI  = (*fakeLambda)(nil)
	_ kmsAPI     = (*fakeKMS)(nil)
	_ logsAPI    = (*fakeLogs)(nil)
)

// ---- ECR, SQS, SNS ----

type fakeECR struct{ repos []ecrtypes.Repository }

func (f *fakeECR) DescribeRepositories(context.Context, *ecr.DescribeRepositoriesInput, ...func(*ecr.Options)) (*ecr.DescribeRepositoriesOutput, error) {
	return &ecr.DescribeRepositoriesOutput{Repositories: f.repos}, nil
}

type fakeSQS struct {
	urls []string
	in   *sqs.ListQueuesInput
}

func (f *fakeSQS) ListQueues(_ context.Context, in *sqs.ListQueuesInput, _ ...func(*sqs.Options)) (*sqs.ListQueuesOutput, error) {
	f.in = in
	return &sqs.ListQueuesOutput{QueueUrls: f.urls}, nil
}

type fakeSNS struct{ arns []string }

func (f *fakeSNS) ListTopics(context.Context, *sns.ListTopicsInput, ...func(*sns.Options)) (*sns.ListTopicsOutput, error) {
	out := &sns.ListTopicsOutput{}
	for _, a := range f.arns {
		out.Topics = append(out.Topics, snstypes.Topic{TopicArn: awssdk.String(a)})
	}
	return out, nil
}

func TestListedButNotPriced(t *testing.T) {
	te := newTestEnv(t)
	ctx := context.Background()

	repos, err := runECR(ctx, te.env, &fakeECR{repos: []ecrtypes.Repository{
		{RepositoryName: awssdk.String("shop/api"), RepositoryArn: awssdk.String("arn:aws:ecr:eu-central-1:123456789012:repository/shop/api"),
			RepositoryUri: awssdk.String("123456789012.dkr.ecr.eu-central-1.amazonaws.com/shop/api")},
		{RepositoryName: awssdk.String("no-arn")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	sq := &fakeSQS{urls: []string{
		"https://sqs.eu-central-1.amazonaws.com/123456789012/orders",
		"https://sqs.eu-central-1.amazonaws.com/111122223333/shared.fifo",
		"",
	}}
	queues, err := runSQS(ctx, te.env, sq)
	if err != nil {
		t.Fatal(err)
	}
	topics, err := runSNS(ctx, te.env, &fakeSNS{arns: []string{"arn:aws:sns:eu-central-1:123456789012:alerts", "arn:aws:sns:eu-central-1:123456789012:events.fifo"}})
	if err != nil {
		t.Fatal(err)
	}
	all := append(append(append([]model.Resource{}, repos...), queues...), topics...)
	checkInvariants(t, all)
	if len(repos) != 2 || len(queues) != 2 || len(topics) != 2 {
		t.Fatalf("got %d repositories, %d queues, %d topics", len(repos), len(queues), len(topics))
	}
	for _, r := range all {
		if r.NotPricedReason != "Usage-based; CostMap does not price it yet." || len(r.Lines) != 0 {
			t.Errorf("%s: %q, %d lines", r.ID, r.NotPricedReason, len(r.Lines))
		}
	}
	if repos[0].Category != model.Containers || repos[1].ID != "arn:aws:ecr:eu-central-1:123456789012:repository/no-arn" {
		t.Errorf("repositories: %+v", repos)
	}
	mustNotContain(t, repos, "dkr.ecr")
	if queues[0].ID != "arn:aws:sqs:eu-central-1:123456789012:orders" || queues[0].Type != "standard" ||
		queues[1].ID != "arn:aws:sqs:eu-central-1:111122223333:shared.fifo" || queues[1].Type != "fifo" {
		t.Errorf("queues: %+v", queues)
	}
	if sq.in.MaxResults == nil || *sq.in.MaxResults != 1000 {
		t.Error("ListQueues must set MaxResults, otherwise the API does not paginate")
	}
	if topics[0].Name != "alerts" || topics[1].Type != "fifo" || topics[0].Category != model.Other {
		t.Errorf("topics: %+v", topics)
	}
	if len(te.price.queries) != 0 {
		t.Error("no price lookups expected")
	}
}

func TestParseQueueURL(t *testing.T) {
	for _, c := range []struct{ url, name, account string }{
		{"https://sqs.eu-central-1.amazonaws.com/123456789012/orders", "orders", "123456789012"},
		{"https://sqs.eu-central-1.amazonaws.com/123456789012/orders/", "orders", "123456789012"},
		{"https://queue.example/notanaccount/q1", "q1", ""},
		{"q-only", "q-only", ""},
		{"", "", ""},
		{"https://sqs.eu-central-1.amazonaws.com", "", ""},
	} {
		n, a := parseQueueURL(c.url)
		if c.url == "https://sqs.eu-central-1.amazonaws.com" {
			// A URL without a path has no queue name; the host must not be mistaken for an account.
			if a != "" {
				t.Errorf("%q: account %q", c.url, a)
			}
			continue
		}
		if n != c.name || a != c.account {
			t.Errorf("%q: got (%q, %q), want (%q, %q)", c.url, n, a, c.name, c.account)
		}
	}
}

func TestCollectorsAreRegistered(t *testing.T) {
	got := map[string]collect.Collector{}
	for _, c := range collect.Collectors() {
		got[c.Name] = c
	}
	for _, name := range []string{"eks", "ecs", "lambda", "logs", "kms", "secretsmanager", "ecr", "sqs", "sns"} {
		c, ok := got[name]
		if !ok || c.Run == nil {
			t.Errorf("collector %q is not registered", name)
		}
		if c.Global {
			t.Errorf("collector %q must be regional", name)
		}
	}
}
