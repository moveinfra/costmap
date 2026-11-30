package price

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

// TestRecipesOffline runs every recipe for both verified regions against the recorded products of testdata/pool.
// Each must give exactly one price, equal to the figure in docs/research/aws-pricing.md where the notes have one.
func TestRecipesOffline(t *testing.T) {
	api := loadPool(t)
	p, _ := testPricer(t, t.TempDir(), false, api)
	ctx := context.Background()
	for _, region := range liveRegions {
		for _, c := range recipeCases() {
			t.Run(region+"/"+c.name, func(t *testing.T) {
				pr, err := p.Lookup(ctx, c.q(region))
				if err != nil {
					t.Fatalf("lookup: %v", err)
				}
				if want := c.want(region); want != 0 && pr.USD != want {
					t.Errorf("USD = %v, want %v", pr.USD, want)
				}
				if len(pr.Tiers) != c.tiers {
					t.Errorf("tiers = %d, want %d: %+v", len(pr.Tiers), c.tiers, pr.Tiers)
				}
				for i, tier := range pr.Tiers {
					last := i == len(pr.Tiers)-1
					if tier.Last != last || (i > 0 && tier.Begin != pr.Tiers[i-1].End) {
						t.Errorf("tiers are not ascending and contiguous: %+v", pr.Tiers)
					}
				}
				if pr.SKU == "" || pr.Unit == "" || pr.UsageType == "" || pr.Effective == "" || pr.Published == "" {
					t.Errorf("incomplete price: %+v", pr)
				}
				if pr.Source() == "" {
					t.Error("empty source")
				}
			})
		}
	}
	// One probe per region for the billing prefix, however many queries pick by usage type.
	probes := map[string]int{}
	for i := 0; i < api.count(); i++ {
		in := api.call(i)
		f := filterMap(in)
		if *in.ServiceCode == "AmazonVPC" && f["CONTAINS usagetype"] == probeUsage {
			probes[f["TERM_MATCH regionCode"]]++
		}
	}
	for _, region := range liveRegions {
		if probes[region] != 1 {
			t.Errorf("%d billing prefix probes for %s, want 1", probes[region], region)
		}
	}
	if max := 2 * len(recipeCases()); api.count() > max {
		t.Errorf("%d API calls for %d lookups", api.count(), max)
	}
}

// TestRecipeTraps checks the pitfalls of the notes on the recorded data.
func TestRecipeTraps(t *testing.T) {
	api := loadPool(t)
	p, _ := testPricer(t, "", false, api)
	ctx := context.Background()
	usage := func(q Query) string {
		t.Helper()
		pr, err := p.Lookup(ctx, q)
		if err != nil {
			t.Fatalf("%s: %v", describe(q), err)
		}
		return pr.UsageType
	}
	// Notes 2.4: the hourly price of a load balancer is not the trust store product.
	if got := usage(QLoadBalancerHour("eu-central-1", LBNetwork)); got != "EUC1-LoadBalancerUsage" {
		t.Errorf("NLB hour usage type = %q", got)
	}
	if got := usage(QLoadBalancerLCU("eu-central-1", LBApplication)); got != "EUC1-LCUUsage" {
		t.Errorf("ALB LCU usage type = %q", got)
	}
	// Notes 2.3: us-east-1 has old products without prefix and new ones with USE1-.
	if got := usage(QLoadBalancerHour("us-east-1", LBApplication)); got != "LoadBalancerUsage" {
		t.Errorf("us-east-1 ALB usage type = %q", got)
	}
	if got := usage(QEFSStorage("us-east-1", EFSIA)); got != "USE1-IATimedStorage-ByteHrs" {
		t.Errorf("us-east-1 EFS IA usage type = %q", got)
	}
	// Notes 5.17: us-east-1 log storage exists twice with the same price; the current (prefixed) one is reported.
	if got := usage(QLogsStorage("us-east-1")); got != "USE1-TimedStorage-ByteHrs" {
		t.Errorf("us-east-1 logs storage usage type = %q", got)
	}
	// Notes 5.3: the snapshot price is not the Outposts or "UnderBilling" product.
	if got := usage(QEBSSnapshot("us-east-1")); got != "EBS:SnapshotUsage" {
		t.Errorf("snapshot usage type = %q", got)
	}
	// Notes 5.11: Deep Archive comes from its own service code.
	if q := QS3Storage("eu-central-1", S3GlacierDeepArchive); q.ServiceCode != "AmazonS3GlacierDeepArchive" {
		t.Errorf("deep archive service code = %q", q.ServiceCode)
	}
	// Notes 5.10: Aurora Standard and I/O-Optimized are different products of one answer.
	std := usage(QAuroraInstance("eu-central-1", "db.r6g.large", AuroraPostgreSQL, false))
	opt := usage(QAuroraInstance("eu-central-1", "db.r6g.large", AuroraPostgreSQL, true))
	if std != "EUC1-InstanceUsage:db.r6g.large" || opt != "EUC1-InstanceUsageIOOptimized:db.r6g.large" {
		t.Errorf("aurora usage types = %q, %q", std, opt)
	}
	// Notes 5.2: io2 IOPS without its tier is three products with three prices.
	if _, err := p.Lookup(ctx, QEBSIOPS("eu-central-1", "io2")); err == nil {
		t.Error("io2 IOPS without a tier must not give a price")
	}
}

// TestRecipesRefuseUnknownArguments: an argument a helper does not know must end as "not priced" without a call.
func TestRecipesRefuseUnknownArguments(t *testing.T) {
	api := loadPool(t)
	p, _ := testPricer(t, "", false, api)
	ctx := context.Background()
	// Warm the billing prefix so that the call count below is about the bad queries only.
	if _, err := p.Lookup(ctx, QPublicIPv4InUse("eu-central-1")); err != nil {
		t.Fatal(err)
	}
	before := api.count()
	noCall := []Query{
		QLoadBalancerHour("eu-central-1", "carrier-pigeon"),
		QLoadBalancerLCU("eu-central-1", LBClassic),
		QEBSIo2IOPS("eu-central-1", 4),
		QRDSStorage("eu-central-1", "PostgreSQL", "gp9", RDSSingleAZ),
		QElastiCacheNode("eu-central-1", "cache.m5.large", "dragonfly"),
		QEC2Instance("eu-central-1", "", "RunInstances", "default"),
	}
	for _, q := range noCall {
		if _, err := p.Lookup(ctx, q); !isNoPrice(err) {
			t.Errorf("%s: error = %v, want ErrNoPrice", describe(q), err)
		}
	}
	if api.count() != before {
		t.Errorf("%d API calls for queries with an empty filter value", api.count()-before)
	}
	unmatched := []Query{
		QRDSInstance("eu-central-1", "db.m5.large", "PostgreSQL", "", "", "Triple-AZ"),
		QRDSIOPS("eu-central-1", "PostgreSQL", "gp2", RDSSingleAZ),
		QRDSThroughput("eu-central-1", "PostgreSQL", "Triple-AZ"),
		QEBSIOPS("eu-central-1", "standard"), // the product is priced per I/O request, not per IOPS-month
		QEBSThroughput("eu-central-1", "gp2"),
		QEC2Instance("eu-central-1", "m5.large", "RunInstances", "moon"),
	}
	for _, q := range unmatched {
		if _, err := p.Lookup(ctx, q); !isNoPrice(err) {
			t.Errorf("%s: error = %v, want ErrNoPrice", describe(q), err)
		}
	}
}

func TestRDSEngineAndLicense(t *testing.T) {
	tests := []struct {
		api, engine, edition string
		ok                   bool
	}{
		{"postgres", "PostgreSQL", "", true}, {"mysql", "MySQL", "", true}, {"mariadb", "MariaDB", "", true},
		{"oracle-ee", "Oracle", "Enterprise", true}, {"oracle-ee-cdb", "Oracle", "Enterprise", true},
		{"oracle-se2", "Oracle", "Standard Two", true}, {"oracle-se2-cdb", "Oracle", "Standard Two", true},
		{"sqlserver-ee", "SQL Server", "Enterprise", true}, {"sqlserver-se", "SQL Server", "Standard", true},
		{"sqlserver-web", "SQL Server", "Web", true}, {"sqlserver-ex", "SQL Server", "Express", true},
		{"db2-se", "Db2", "Standard", true}, {"db2-ae", "Db2", "Advanced", true},
		{"aurora-postgresql", "", "", false}, {"aurora-mysql", "", "", false}, {"", "", "", false},
	}
	for _, tc := range tests {
		e, ed, ok := RDSEngine(tc.api)
		if e != tc.engine || ed != tc.edition || ok != tc.ok {
			t.Errorf("RDSEngine(%q) = %q, %q, %v", tc.api, e, ed, ok)
		}
	}
	lic := []struct{ engine, api, want string }{
		{"PostgreSQL", "postgresql-license", ""}, {"MySQL", "general-public-license", ""},
		{"SQL Server", "license-included", "License included"},
		{"Oracle", "bring-your-own-license", "Bring your own license"},
		{"Oracle", "license-included", "License included"},
		{"Db2", "bring-your-own-license", "Bring your own license"},
	}
	for _, tc := range lic {
		if got := RDSLicense(tc.engine, tc.api); got != tc.want {
			t.Errorf("RDSLicense(%q, %q) = %q, want %q", tc.engine, tc.api, got, tc.want)
		}
	}
	if got := RDSLicense("Oracle", "something-new"); got == "" || got == "License included" {
		t.Errorf("an unknown Oracle licence model must not turn into a known one or into no filter: %q", got)
	}
}

func TestRecipeQueryShapes(t *testing.T) {
	q := QEC2Instance("eu-central-1", "m5.large", "RunInstances:00g0", "host")
	if q.Filters["operation"] != "RunInstances" || q.Filters["tenancy"] != "Host" || q.Filters["capacitystatus"] != "Used" {
		t.Errorf("EC2 query = %+v", q)
	}
	if _, ok := q.Filters["productFamily"]; ok {
		t.Error("EC2 instance query must not filter on productFamily (bare metal is another family)")
	}
	if q := QRoute53HostedZone(); q.Region != "" {
		t.Errorf("Route 53 is global, region = %q", q.Region)
	}
	if q := QDataTransferOut("eu-central-1"); q.Region != "" || q.Filters["fromRegionCode"] != "eu-central-1" {
		t.Errorf("data transfer query = %+v", q)
	}
	if q := QKMSKey("eu-central-1"); q.UsageType != "" || q.ServiceCode != "awskms" {
		t.Errorf("KMS query = %+v", q)
	}
	if q := QRDSInstance("r", "db.m5.large", "SQL Server", "Standard", "License included", RDSMultiAZ); q.UsageType != "MirrorUsage:*" {
		t.Errorf("SQL Server Multi-AZ usage type = %q", q.UsageType)
	}
	if q := QRDSInstance("r", "db.m5.large", "PostgreSQL", "", "", RDSSingleAZ); len(q.Filters) != 4 {
		t.Errorf("edition and licence filters must be left out when empty: %+v", q.Filters)
	}
}

// TestEveryRecipeIsTestedAndDocumented reads recipes.go: every exported Q... helper must be used in recipeCases
// (so the offline and the live test cover it) and must cite the notes in its doc comment.
func TestEveryRecipeIsTestedAndDocumented(t *testing.T) {
	fset := token.NewFileSet()
	src, err := parser.ParseFile(fset, "recipes.go", nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	cases, err := parser.ParseFile(fset, "cases_test.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	used := map[string]bool{}
	ast.Inspect(cases, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			used[id.Name] = true
		}
		return true
	})
	n := 0
	for _, d := range src.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || !fn.Name.IsExported() {
			continue
		}
		if fn.Doc == nil || !strings.Contains(strings.Join(strings.Fields(fn.Doc.Text()), " "), "notes section") {
			t.Errorf("%s: the doc comment must cite the notes section", fn.Name.Name)
		}
		if strings.HasPrefix(fn.Name.Name, "Q") {
			n++
			if !used[fn.Name.Name] {
				t.Errorf("%s is not covered by recipeCases", fn.Name.Name)
			}
		}
	}
	if n < 40 {
		t.Errorf("only %d recipes found", n)
	}
}
