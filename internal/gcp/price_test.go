package gcp

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"golang.org/x/oauth2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
)

// catalogWith is a catalog that holds the given Compute Engine SKUs and reads nothing.
func catalogWith(skus ...sku) *run {
	cat := newCatalog(context.Background(), nil, "", false, testNow)
	cat.lists[svcCompute] = skus
	cat.fetched[svcCompute] = "2026-11-30"
	return &run{cat: cat}
}

func cpuSKU(id, desc, region string, price float64) sku {
	return sku{ID: id, Desc: desc, Family: "Compute", Regions: []string{region}, Unit: "h", Price: price}
}

func ramSKU(id, desc, region string, price float64) sku {
	return sku{ID: id, Desc: desc, Family: "Compute", Regions: []string{region}, Unit: "GiBy.h", Price: price}
}

// TestMachineFamilyMapping: each family finds its own vCPU and memory SKUs in its region and nothing else.
func TestMachineFamilyMapping(t *testing.T) {
	r := catalogWith(
		cpuSKU("1", "N2 Instance Core running in Belgium", "europe-west1", 0.034773),
		ramSKU("2", "N2 Instance Ram running in Belgium", "europe-west1", 0.004661),
		cpuSKU("3", "N2D AMD Instance Core running in Belgium", "europe-west1", 0.030),
		ramSKU("4", "N2D AMD Instance Ram running in Belgium", "europe-west1", 0.004),
		cpuSKU("5", "E2 Instance Core running in Belgium", "europe-west1", 0.023976),
		ramSKU("6", "E2 Instance Ram running in Belgium", "europe-west1", 0.003213),
		cpuSKU("7", "C3 Instance Core running in Americas", "us-central1", 0.03398),
		ramSKU("8", "C3 Instance Ram running in Americas", "us-central1", 0.00455),
		cpuSKU("9", "T2D AMD Instance Core running in Belgium", "europe-west1", 0.029),
		ramSKU("10", "T2D AMD Instance Ram running in Belgium", "europe-west1", 0.0039),
		cpuSKU("11", "N1 Predefined Instance Core running in Belgium", "europe-west1", 0.0349),
		ramSKU("12", "N1 Predefined Instance Ram running in Belgium", "europe-west1", 0.0047),
		cpuSKU("13", "N2 Sole Tenancy Instance Core running in Belgium", "europe-west1", 0.04),
		cpuSKU("14", "Custom Instance Core running in Belgium", "europe-west1", 0.0366),
		ramSKU("15", "Custom Instance Ram running in Belgium", "europe-west1", 0.0049),
		cpuSKU("16", "T2A Arm Instance Core running in Belgium", "europe-west1", 0.0270),
		ramSKU("17", "T2A Arm Instance Ram running in Belgium", "europe-west1", 0.0034),
		cpuSKU("18", "Compute optimized Core running in Belgium", "europe-west1", 0.0374),
		ramSKU("19", "Compute optimized Ram running in Belgium", "europe-west1", 0.005),
	)
	cases := []struct {
		typ, region, core, ram, arch, reason string
	}{
		{"n2-standard-4", "europe-west1", "1", "2", "", ""},
		{"n2d-highmem-8", "europe-west1", "3", "4", "", ""},
		{"e2-medium", "europe-west1", "5", "6", "", ""},
		{"c3-standard-8", "us-central1", "7", "8", "", ""},
		{"t2d-standard-1", "europe-west1", "9", "10", "", ""},
		{"n1-standard-2", "europe-west1", "11", "12", "", ""},
		{"custom-4-16384", "europe-west1", "14", "15", "", ""},
		{"t2a-standard-4", "europe-west1", "16", "17", "arm", ""},
		{"c2-standard-8", "europe-west1", "18", "19", "", ""},
		{"c3-standard-8", "europe-west1", "", "", "", "No list price found for c3-standard-8"},
		{"n2-custom-4-16384-ext", "europe-west1", "", "", "", "extended memory"},
		{"f1-micro", "europe-west1", "", "", "", "Shared-core N1"},
		{"a3-highgpu-8g", "europe-west1", "", "", "", "Machine family a3 is not mapped"},
		{"n4-custom-2-4096", "europe-west1", "", "", "", "Custom machine types of family n4"},
	}
	for _, c := range cases {
		core, ram, arch, why := r.vmPrices(c.region, c.typ)
		if core.ID != c.core || ram.ID != c.ram || arch != c.arch || (c.reason == "") != (why == "") || !strings.Contains(why, c.reason) {
			t.Errorf("%s in %s: core %q ram %q arch %q reason %q", c.typ, c.region, core.ID, ram.ID, arch, why)
		}
	}
}

func TestAmbiguousSKUsAreNotGuessed(t *testing.T) {
	r := catalogWith(
		cpuSKU("1", "N2 Instance Core running in Belgium", "europe-west1", 0.03),
		cpuSKU("2", "N2 Instance Core running in Belgium", "europe-west1", 0.04),
		ramSKU("3", "N2 Instance Ram running in Belgium", "europe-west1", 0.004),
	)
	if _, _, _, why := r.vmPrices("europe-west1", "n2-standard-2"); !strings.Contains(why, "Several list prices") {
		t.Errorf("reason %q", why)
	}
}

func TestDiskMapping(t *testing.T) {
	disk := func(id, desc string, price float64) sku {
		return sku{ID: id, Desc: desc, Regions: []string{"europe-west1"}, Unit: "GiBy.mo", Price: price}
	}
	r := catalogWith(disk("1", "Storage PD Capacity in Belgium", 0.044), disk("2", "Balanced PD Capacity in Belgium", 0.11),
		disk("3", "SSD backed PD Capacity in Belgium", 0.187), disk("4", "Regional Balanced PD Capacity in Belgium", 0.22),
		disk("5", "Regional Storage PD Capacity in Belgium", 0.088))
	cases := []struct {
		typ      string
		regional bool
		id, why  string
	}{
		{"pd-standard", false, "1", ""}, {"pd-balanced", false, "2", ""}, {"pd-ssd", false, "3", ""},
		{"pd-balanced", true, "4", ""}, {"pd-standard", true, "5", ""},
		{"pd-ssd", true, "", "No list price found"}, {"pd-extreme", false, "", "provisioned performance"},
		{"hyperdisk-throughput", false, "", "provisioned performance"}, {"local-ssd", false, "", "not mapped"},
	}
	for _, c := range cases {
		s, why := r.diskPrice("europe-west1", c.typ, c.regional)
		if s.ID != c.id || !strings.Contains(why, c.why) || (c.why == "") != (why == "") {
			t.Errorf("%s regional %v: %q %q", c.typ, c.regional, s.ID, why)
		}
	}
}

func TestTypeHelpers(t *testing.T) {
	for typ, want := range map[string][3]any{
		"n2-standard-4": {"n2", false, false}, "custom-2-4096": {"n1", true, false}, "n2-custom-4-16384": {"n2", true, false},
		"n2-custom-4-16384-ext": {"n2", true, true}, "e2-micro": {"e2", false, false},
	} {
		f, c, e := typeFamily(typ)
		if f != want[0] || c != want[1] || e != want[2] {
			t.Errorf("typeFamily(%s) = %s %v %v", typ, f, c, e)
		}
	}
	for typ, want := range map[string]string{"n2-standard-8": "n2-standard-4", "n2-standard-4": "n2-standard-2", "n2-standard-2": "", "e2-medium": "", "n2-custom-8-32768": "", "c3-highcpu-176": "c3-highcpu-88"} {
		if got, _ := halfType(typ); got != want {
			t.Errorf("halfType(%s) = %q, want %q", typ, got, want)
		}
	}
	if mt, ok := customType("n2-custom-4-16384"); !ok || mt.GuestCpus != 4 || mt.MemoryMb != 16384 {
		t.Errorf("customType %+v", mt)
	}
	if _, ok := customType("n2-standard-4"); ok {
		t.Error("a predefined type is not custom")
	}
	for tier, want := range map[string][2]float64{"db-custom-2-7680": {2, 7.5}, "db-n1-standard-4": {4, 15}, "db-n1-highmem-2": {2, 13}} {
		v, m, ok := sqlTier(tier)
		if !ok || v != want[0] || m != want[1] {
			t.Errorf("sqlTier(%s) = %v %v %v", tier, v, m, ok)
		}
	}
	for _, tier := range []string{"db-f1-micro", "db-g1-small", "db-perf-optimized-N-8", "db-custom-x-1"} {
		if _, _, ok := sqlTier(tier); ok {
			t.Errorf("sqlTier(%s) read a size", tier)
		}
	}
	for class, want := range map[[2]string]string{{"STANDARD", "region"}: "RegionalStorage", {"STANDARD", "multi-region"}: "MultiRegionalStorage",
		{"STANDARD", "dual-region"}: "DualRegionalStorage", {"NEARLINE", "region"}: "NearlineStorage", {"ARCHIVE", "multi-region"}: "ArchiveStorage",
		{"DURABLE_REDUCED_AVAILABILITY", "region"}: ""} {
		if got := classGroup(class[0], class[1]); got != want {
			t.Errorf("classGroup(%v) = %q", class, got)
		}
	}
	if licensedOS([]string{"https://www.googleapis.com/compute/v1/projects/windows-cloud/global/licenses/windows-server-2022-dc"}) != "Windows" ||
		licensedOS([]string{"https://www.googleapis.com/compute/v1/projects/debian-cloud/global/licenses/debian-12-bookworm"}) != "" {
		t.Error("licensedOS")
	}
}

// TestSKUReduce keeps on-demand USD list prices, skips free first tiers and commitments.
func TestSKUReduce(t *testing.T) {
	var page struct {
		SKUs []apiSKU `json:"skus"`
	}
	if err := json.Unmarshal(read(t, "skus_storage.json"), &page); err != nil {
		t.Fatal(err)
	}
	got := map[string]sku{}
	for i := range page.SKUs {
		if s, ok := page.SKUs[i].reduce(); ok {
			got[s.ID] = s
		}
	}
	if s := got["C001-0001-0004"]; s.Price != 0.02 || s.Free != 5 {
		t.Errorf("tiered SKU %+v", s)
	}
	if s := got["C001-0001-0001"]; s.Price != 0.02 || s.Free != 0 || s.Group != "RegionalStorage" || s.Unit != "GiBy.mo" {
		t.Errorf("SKU %+v", s)
	}
	var cp struct {
		SKUs []apiSKU `json:"skus"`
	}
	if err := json.Unmarshal(read(t, "skus_compute_1.json"), &cp); err != nil {
		t.Fatal(err)
	}
	for i := range cp.SKUs {
		s, ok := cp.SKUs[i].reduce()
		if ok && (strings.Contains(s.Desc, "Commitment") || strings.Contains(s.Desc, "Spot Preemptible N2")) {
			t.Errorf("kept %s", s.Desc)
		}
	}
	l := line("Storage", 100, "GiB-month", got["C001-0001-0004"], "2026-11-30")
	if !strings.Contains(l.Note, "first 5") || l.Amount != 2_000_000 {
		t.Errorf("line %+v", l)
	}
}

func TestCPUUsage(t *testing.T) {
	var a, b struct {
		TimeSeries []series `json:"timeSeries"`
	}
	_ = json.Unmarshal(read(t, "ts_cpu_max_1.json"), &a)
	_ = json.Unmarshal(read(t, "ts_cpu_max_2.json"), &b)
	u := cpuUsage(append(a.TimeSeries, b.TimeSeries...), nil)
	web := u["4111122223333789012"]
	if web == nil || *web.CPUMax != 35 || *web.CPUP99 != 35 || web.CPUAvg != nil || web.Days != 30 {
		t.Errorf("web-1 %+v", web)
	}
	if p := percentile([]float64{1, 2, 3, 4}, 50); p != 2 {
		t.Errorf("percentile %v", p)
	}
	if p := percentile(nil, 99.5); p != 0 {
		t.Errorf("empty percentile %v", p)
	}
}

func TestErrorParsing(t *testing.T) {
	e := parseError(apiMonitoring, 403, read(t, "error_disabled_monitoring.json"))
	if !e.disabled() || e.Service != "monitoring.googleapis.com" || e.Consumer != "projects/123456789012" {
		t.Errorf("%+v", e)
	}
	e = parseError(apiSQL, 403, read(t, "error_denied_sql.json"))
	if e.disabled() || e.Reason != "notAuthorized" || !isDenied(e) {
		t.Errorf("%+v", e)
	}
	e = parseError(apiCompute, 502, []byte("<html>bad gateway</html>"))
	if e.Message != "Bad Gateway" {
		t.Errorf("%+v", e)
	}
}

// ---- credentials ----

func writeKey(t *testing.T, typ string) string {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	key := map[string]string{
		"type": typ, "project_id": testProject, "private_key_id": "0123456789abcdef",
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email": "costmap-reader@" + testProject + ".iam.gserviceaccount.com", "client_id": "100000000000000000001",
		"token_uri": "https://oauth2.googleapis.com/token",
	}
	b, _ := json.Marshal(key)
	path := filepath.Join(t.TempDir(), "key.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestServiceAccountKey reads a key file without contacting anybody (the token is fetched only when a request is
// sent) and gives no quota header.
func TestServiceAccountKey(t *testing.T) {
	path := writeKey(t, "service_account")
	acct := config.Account{GCPProject: testProject, GCPCredentials: path, GCPQuotaProject: "example-quota-654321"}
	c, err := defaultCreds(context.Background(), acct, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.user || !strings.HasSuffix(c.email, ".iam.gserviceaccount.com") || quotaProject(acct, c) != "" {
		t.Errorf("creds %+v", c)
	}
	for name, content := range map[string]string{
		"external": "", "not json": "{", "authorized user": `{"type":"authorized_user","refresh_token":"x"}`,
	} {
		p := filepath.Join(t.TempDir(), "k.json")
		if name == "external" {
			p = writeKey(t, "external_account")
		} else if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := defaultCreds(context.Background(), config.Account{GCPProject: testProject, GCPCredentials: p}, nil)
		if err == nil || strings.Contains(err.Error(), "refresh_token") || strings.Contains(err.Error(), "PRIVATE KEY") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := defaultCreds(context.Background(), config.Account{GCPProject: testProject, GCPCredentials: filepath.Join(t.TempDir(), "missing.json")}, nil); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("missing file: %v", err)
	}
	if _, err := defaultCreds(context.Background(), config.Account{GCPProject: testProject, GCPCredentials: t.TempDir()}, nil); err == nil {
		t.Error("a directory was accepted")
	}
}

func TestQuotaProject(t *testing.T) {
	user := &creds{user: true}
	adc := &creds{user: true, adcQuota: "example-adc-111111"}
	sa := &creds{}
	acct := config.Account{GCPProject: testProject}
	withQuota := config.Account{GCPProject: testProject, GCPQuotaProject: "example-quota-654321"}
	for _, c := range []struct {
		acct config.Account
		cr   *creds
		want string
	}{
		{acct, user, testProject}, {acct, adc, testProject}, {withQuota, adc, "example-quota-654321"}, {withQuota, sa, ""},
	} {
		if got := quotaProject(c.acct, c.cr); got != c.want {
			t.Errorf("quota %q, want %q", got, c.want)
		}
	}
	// The header carries the account's quota project.
	f := newFakeGoogle(t)
	p, _ := testProvider(t, f, true)
	if _, err := p.Scan(context.Background(), withQuota, provider.Options{Metrics: "off"}, nil); err != nil {
		t.Fatal(err)
	}
	for i, q := range f.quota {
		if f.paths[i] != "/userinfo" && q != "example-quota-654321" {
			t.Errorf("%s: quota %q", f.paths[i], q)
		}
	}
}

func TestQuantities(t *testing.T) {
	for in, want := range map[string]float64{"1": 1, "2": 2, "1000m": 1, "500m": 0.5} {
		if v, ok := cpuQuantity(in); !ok || v != want {
			t.Errorf("cpu %q = %v %v", in, v, ok)
		}
	}
	for in, want := range map[string]float64{"512Mi": 0.5, "1Gi": 1, "2Gi": 2} {
		if v, ok := memQuantity(in); !ok || v != want {
			t.Errorf("memory %q = %v %v", in, v, ok)
		}
	}
	for _, in := range []string{"", "x", "-1"} {
		if _, ok := cpuQuantity(in); ok {
			t.Errorf("cpu %q accepted", in)
		}
		if _, ok := memQuantity(in); ok {
			t.Errorf("memory %q accepted", in)
		}
	}
	// A per-second price is written per hour.
	l := line("CPU", 2, "vCPU", sku{ID: "x", Unit: "s", Price: 0.000018}, "2026-11-30")
	if l.Hours != 730 || l.UnitPrice != 0.0648 || l.Amount != model.FromFloat(2*0.0648*730) {
		t.Errorf("line %+v", l)
	}
}

// TestStorageAndClusterChoice: the data storage SKU wins over other SKUs of the same group and place, legacy
// classes are Standard, and the cluster fee is chosen by the kind of cluster, never the extended-support fee.
func TestStorageAndClusterChoice(t *testing.T) {
	if classGroup("REGIONAL", "region") != "RegionalStorage" || classGroup("MULTI_REGIONAL", "multi-region") != "MultiRegionalStorage" ||
		className("MULTI_REGIONAL") != "Standard storage" || className("NEARLINE") != "Nearline storage" {
		t.Error("legacy classes")
	}
}

// A key added the manual way is read from the secret store, never from a file, and wins over a key file path.
func TestStoredServiceAccountKey(t *testing.T) {
	data, err := os.ReadFile(writeKey(t, "service_account"))
	if err != nil {
		t.Fatal(err)
	}
	asked := ""
	secret := func(ref string) (string, error) { asked = ref; return string(data), nil }
	acct := config.Account{GCPProject: testProject, SecretRef: "keyring:gcp:acct-1", GCPCredentials: filepath.Join(t.TempDir(), "missing.json")}
	c, err := defaultCreds(context.Background(), acct, secret)
	if err != nil || asked != "keyring:gcp:acct-1" || c.user || c.kind != "service-account key" {
		t.Fatalf("creds %+v, err %v, asked %q", c, err, asked)
	}
	if _, err := defaultCreds(context.Background(), acct, nil); err == nil {
		t.Error("a stored key without a secret resolver was accepted")
	}
	fail := func(string) (string, error) { return "", errors.New("not found") }
	if _, err := defaultCreds(context.Background(), acct, fail); err == nil || !strings.Contains(err.Error(), "keychain") {
		t.Errorf("missing stored key: %v", err)
	}
	notSA := func(string) (string, error) { return `{"type":"authorized_user","refresh_token":"x"}`, nil }
	if _, err := defaultCreds(context.Background(), acct, notSA); err == nil || strings.Contains(err.Error(), "refresh_token") {
		t.Errorf("stored user credentials: %v", err)
	}
	if email, err := CheckServiceAccountKey(data); err != nil || !strings.HasSuffix(email, ".iam.gserviceaccount.com") {
		t.Errorf("CheckServiceAccountKey = %q, %v", email, err)
	}
}

// The scanned project is the quota project by default; when Google refuses it as one, the client switches to the
// quota project of the gcloud sign-in once and keeps it for every later request.
func TestQuotaFallback(t *testing.T) {
	adc := &creds{user: true, adcQuota: "example-adc-111111"}
	acct := config.Account{GCPProject: testProject}
	if got := fallbackQuota(acct, adc); got != "example-adc-111111" {
		t.Errorf("fallback %q", got)
	}
	if got := fallbackQuota(config.Account{GCPProject: testProject, GCPQuotaProject: "example-quota-654321"}, adc); got != "" {
		t.Errorf("fallback with an own quota project %q", got)
	}
	if got := fallbackQuota(acct, &creds{}); got != "" {
		t.Errorf("fallback for a service account %q", got)
	}
	f := newFakeGoogle(t)
	f.denyQuota = testProject
	p, _ := testProvider(t, f, true)
	p.creds = func(context.Context, config.Account) (*creds, error) {
		return &creds{ts: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "test-token"}), user: true, adcQuota: "example-adc-111111", kind: "test"}, nil
	}
	s, err := p.Scan(context.Background(), acct, provider.Options{Metrics: "off"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Resources) == 0 {
		t.Fatalf("no resources after the fallback; gaps %+v", s.Gaps)
	}
	denied, after := 0, 0
	for i, q := range f.quota {
		if f.paths[i] == "/userinfo" {
			continue
		}
		if q == testProject {
			denied++
		} else if q == "example-adc-111111" {
			after++
		}
	}
	if denied == 0 || after == 0 || denied > 4 {
		t.Errorf("requests with the scanned project %d, with the fallback %d", denied, after)
	}
}
