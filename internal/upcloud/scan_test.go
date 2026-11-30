package upcloud

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
)

func TestID(t *testing.T) {
	if got := New(nil).ID(); got != "upcloud" {
		t.Errorf("ID() = %q", got)
	}
}

func TestCheck(t *testing.T) {
	f := newFakeAPI(t, realRoutes())
	id, err := testProvider(f).Check(context.Background(), testAccount)
	if err != nil {
		t.Fatal(err)
	}
	if id.CloudID != "exampleuser1" || id.Detail == "" || len(id.Warnings) != 1 || id.MainAccount != "exampleuser1" {
		t.Errorf("identity = %+v", id)
	}
	reqs := f.requests()
	if len(reqs) != 2 || reqs[0].Path != "/1.3/account" || reqs[1].Path != "/1.3/account/list" {
		t.Fatalf("requests = %+v", reqs)
	}
	for _, r := range reqs {
		if r.Method != "GET" || r.UserAgent != "costmap" || r.Auth != "Bearer "+testToken {
			t.Errorf("request = %+v", r)
		}
	}
}

// The main account of a sub-account is the account of type "main" in the list; a list that cannot be read, or that
// names no single main account, leaves MainAccount empty without failing the check.
func TestCheckMainAccount(t *testing.T) {
	list := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(body)) }
	}
	sub := `{"accounts":{"account":[{"type":"main","username":"boss"},{"type":"sub","username":"exampleuser1"}]}}`
	two := `{"accounts":{"account":[{"type":"main","username":"a"},{"type":"main","username":"b"}]}}`
	none := `{"accounts":{"account":[{"type":"sub","username":"exampleuser1"}]}}`
	for name, tc := range map[string]struct {
		route any
		want  string
	}{
		"sub-account":   {list(sub), "boss"},
		"two mains":     {list(two), ""},
		"no main":       {list(none), ""},
		"list missing":  {nil, ""},
		"list is wrong": {list(`[1,2`), ""},
	} {
		routes := realRoutes()
		if tc.route == nil {
			delete(routes, "/1.3/account/list")
		} else {
			routes["/1.3/account/list"] = tc.route
		}
		id, err := testProvider(newFakeAPI(t, routes)).Check(context.Background(), testAccount)
		if err != nil || id.MainAccount != tc.want || id.CloudID != "exampleuser1" {
			t.Errorf("%s: %+v, %v; want main account %q", name, id, err, tc.want)
		}
	}
}

// The scan of the fixtures recorded from the real account must reproduce section 7 of the research note.
func TestScanRealAccountFixtures(t *testing.T) {
	f := newFakeAPI(t, realRoutes())
	var events []provider.Event
	p := testProvider(f)
	scan, err := p.Scan(context.Background(), testAccount, provider.Options{Billed: true, Metrics: "all"}, func(e provider.Event) { events = append(events, e) })
	if err != nil {
		t.Fatal(err)
	}
	if scan.AccountID != "upcloud-test" || scan.AccountName != "Test account" || scan.Provider != "upcloud" ||
		scan.CloudID != "exampleuser1" || scan.Currency != "EUR" || scan.HoursPerMonth != "672 for server plans, 720 otherwise" ||
		scan.PriceDate != "2026-11-29" || scan.BilledPeriod != "2026-11" || !scan.Started.Equal(fixedNow) || scan.Finished.IsZero() {
		t.Errorf("scan header: %+v", scan)
	}
	if len(scan.Gaps) != 0 {
		t.Errorf("gaps: %+v", scan.Gaps)
	}
	if len(scan.Resources) != 3 {
		t.Fatalf("%d resources, want 3 (server, storage, address)", len(scan.Resources))
	}

	// Server: 1.2053 credits/h = 0.012053 EUR/h x 672 h = 8.099616 EUR; billed 7.7701 EUR for 672 hours.
	srv := find(t, scan.Resources, serverUUID)
	if m, cur, ok := srv.Monthly(); !ok || m != 8099616 || cur != "EUR" {
		t.Errorf("server estimate = %d %s %v, want 8099616 EUR", m, cur, ok)
	}
	if srv.Billed == nil || srv.Billed.Amount != 7770100 || srv.Billed.Hours != 672 || srv.Billed.Currency != "EUR" || srv.Billed.Period != "2026-11" {
		t.Errorf("server billed = %+v", srv.Billed)
	}
	if srv.Category != model.Compute || srv.Kind != "upcloud.server" || srv.Name != "Example title 1" || srv.ShortID != "00aaaaaa" ||
		srv.Region != "fi-hel1" || srv.State != "started" || srv.Type != "1xCPU-1GB" || srv.Created == nil ||
		len(srv.Addresses) != 1 || srv.Addresses[0] != "203.0.113.10" {
		t.Errorf("server fields: %+v", srv)
	}
	if srv.Attrs["plan_family"] != "general_purpose" || srv.Attrs["cores"] != "1" || srv.Attrs["memory_mb"] != "1024" || srv.Attrs["firewall"] != "on" {
		t.Errorf("server attrs: %v", srv.Attrs)
	}
	// 1229035393 bytes = 1.145 GiB sent this month, free.
	if l := lineOf(t, srv, "Public outbound transfer"); l.Basis != model.BasisFree || l.Quantity != 1.145 || l.Amount != 0 {
		t.Errorf("transfer line: %+v", l)
	}
	// Statistics: "0 %", "0 %", "8.6 hours", Out "1.2 GiB", In "1.4 GiB"; the server is older than 30 days. The rounded
	// "0 %" average is replaced by the exact one from the CPU time (8.6 h / 720 h on 1 core = 1.19 %), and the rounded
	// "0 %" peak, below that average, is dropped.
	u := srv.Usage
	if u == nil || u.Days != 30 || u.CPUAvg == nil || *u.CPUAvg != 1.19 || u.CPUMax != nil || u.CPUP99 != nil ||
		u.Extra["cpu_hours"] != 8.6 || u.NetOutGB == nil || *u.NetOutGB != 1.2 || u.NetInGB == nil || *u.NetInGB != 1.4 {
		t.Errorf("usage: %+v", u)
	}

	// Storage and address are part of the plan: included, zero, naming the server, attached to it, no billing entry.
	for _, id := range []string{storageUUID, "ip/203.0.113.10"} {
		r := find(t, scan.Resources, id)
		if len(r.Lines) != 1 || r.Lines[0].Basis != model.BasisIncluded || r.Lines[0].Amount != 0 ||
			!strings.Contains(r.Lines[0].Note, `server "Example title 1"`) {
			t.Errorf("%s lines: %+v", id, r.Lines)
		}
		if len(r.AttachedTo) != 1 || r.AttachedTo[0] != serverUUID {
			t.Errorf("%s AttachedTo: %v", id, r.AttachedTo)
		}
		if r.Billed != nil {
			t.Errorf("%s has a billed amount", id)
		}
		if _, _, ok := r.Monthly(); ok {
			t.Errorf("%s has a monthly estimate", id)
		}
	}
	if r := find(t, scan.Resources, storageUUID); r.Kind != "upcloud.storage" || r.Category != model.Storage || r.Type != "maxiops" || r.Attrs["size_gib"] != "25" || len(r.Tags) != 0 {
		t.Errorf("storage: %+v", r)
	}
	if r := find(t, scan.Resources, "ip/203.0.113.10"); r.Kind != "upcloud.ip" || r.Category != model.Network {
		t.Errorf("address: %+v", r)
	}

	// Billing: 37 entries in the month, one of them the live server. 36 are deleted resources:
	// 26 servers, 6 object storage services, 1 database, 3 storages. All amounts together are the account total.
	if len(scan.Unseen) != 36 {
		t.Fatalf("%d unseen, want 36", len(scan.Unseen))
	}
	total := srv.Billed.Amount
	kinds := map[string]int{}
	ids := map[string]bool{}
	for _, r := range scan.Unseen {
		total += r.Billed.Amount
		kinds[r.Kind]++
		if ids[r.ID] {
			t.Errorf("duplicate unseen id %s", r.ID)
		}
		ids[r.ID] = true
		if r.State != "deleted" || !strings.HasPrefix(r.NotPricedReason, "In the billing summary but not in the account now (deleted this month, or not visible to this token).") || len(r.Lines) != 0 || r.Billed.Period != "2026-11" {
			t.Errorf("unseen resource: %+v", r)
		}
	}
	if total != 13521800 {
		t.Errorf("billed total = %d micro-EUR, want 13521800 (13.5218 EUR)", total)
	}
	if kinds["upcloud.server"] != 26 || kinds["upcloud.objectstorage"] != 6 || kinds["upcloud.database"] != 1 || kinds["upcloud.storage"] != 3 {
		t.Errorf("unseen kinds: %v", kinds)
	}

	// Notes: billed total and the transfer pool (22729750055 B = 21.17 GiB; 1616.00 GiB; 1657.14 GiB).
	notes := strings.Join(scan.Notes, "\n")
	for _, want := range []string{BilledNote, "21.17 GiB sent", "1616.00 GiB", "projected 1657.14 GiB"} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes lack %q:\n%s", want, notes)
		}
	}

	// Calls: only GET, all with the token and the user agent; unused services are not queried.
	paths := f.paths()
	for _, r := range f.requests() {
		if r.Method != http.MethodGet || r.Auth != "Bearer "+testToken || r.UserAgent != "costmap" {
			t.Errorf("request %+v", r)
		}
		// The zone of the account's resources and the zones its server is compared in.
		if r.Path == "/1.3/price" && r.Query != "zone=de-fra1&zone=es-mad1&zone=fi-hel1&zone=nl-ams1&zone=pl-waw1&zone=se-sto1&zone=uk-lon1&zone=us-nyc1" {
			t.Errorf("price query = %q", r.Query)
		}
		if r.Path == "/1.3/storage/private" && r.Query != "limit=100&offset=0" {
			t.Errorf("storage query = %q", r.Query)
		}
	}
	for _, p := range []string{"/1.3/network", "/1.3/router", "/1.3/gateway", "/1.3/load-balancer", "/1.3/database", "/1.3/object-storage-2", "/1.3/kubernetes", "/1.3/file-storage"} {
		if paths[p] != 0 {
			t.Errorf("%s was called although resource-usage shows none in use", p)
		}
	}
	if len(paths) != 12 {
		t.Errorf("%d distinct paths called: %v", len(paths), paths)
	}

	// The VNC password of the server detail must not survive anywhere in the result.
	out, _ := json.Marshal(scan)
	if strings.Contains(string(out), "EXAMPLE0") || strings.Contains(string(out), testToken) {
		t.Error("the scan contains the remote access password or the token")
	}

	// Progress events.
	seen := map[string]string{}
	for _, e := range events {
		if e.AccountID != "upcloud-test" || !strings.HasPrefix(e.Scope, "upcloud / ") {
			t.Errorf("event %+v", e)
		}
		seen[e.Scope] = e.Status
	}
	if seen["upcloud / servers"] != "done" || seen["upcloud / gateways"] != "skipped" || seen["upcloud / billing summary"] != "done" {
		t.Errorf("events: %v", seen)
	}
}

func TestScanOptionsOff(t *testing.T) {
	f := newFakeAPI(t, realRoutes())
	scan := scanWith(t, f, provider.Options{Billed: false, Metrics: "cost"})
	if scan.BilledPeriod != "" || len(scan.Unseen) != 0 {
		t.Errorf("billing was read: %q, %d unseen", scan.BilledPeriod, len(scan.Unseen))
	}
	for _, r := range scan.Resources {
		if r.Billed != nil || r.Usage != nil {
			t.Errorf("%s has billed or usage data", r.ID)
		}
	}
	for p := range f.paths() {
		if strings.Contains(p, "/billing/") || strings.Contains(p, "/stats/") {
			t.Errorf("unexpected call %s", p)
		}
	}
	if scan.Currency != "EUR" {
		t.Errorf("currency = %q", scan.Currency)
	}
}

func TestScanUnauthorized(t *testing.T) {
	f := newFakeAPI(t, realRoutes())
	p := newProvider(func(string) (string, error) { return "ucat_WRONG", nil })
	p.baseURL = f.srv.URL
	scan, err := p.Scan(context.Background(), testAccount, provider.Options{Billed: true}, nil)
	if scan != nil || !errors.Is(err, errAuth) {
		t.Fatalf("Scan = %v, %v; want the authentication error", scan, err)
	}
	if strings.Contains(err.Error(), "ucat_") {
		t.Error("the error contains the token")
	}
	if n := len(f.requests()); n != 1 {
		t.Errorf("%d requests after a rejected token, want 1", n)
	}
	if _, err := p.Check(context.Background(), testAccount); !errors.Is(err, errAuth) {
		t.Errorf("Check error = %v", err)
	}
}

func TestSecretErrors(t *testing.T) {
	cases := map[string]func(string) (string, error){
		"lookup failed": func(string) (string, error) { return "", errors.New("keyring locked") },
		"empty":         func(string) (string, error) { return "  \n", nil },
		"bad chars":     func(string) (string, error) { return "ucat_a\r\nX-Evil: 1", nil },
	}
	for name, secret := range cases {
		p := newProvider(secret)
		p.baseURL = "http://127.0.0.1:1"
		if _, err := p.Scan(context.Background(), testAccount, provider.Options{}, nil); err == nil || strings.Contains(err.Error(), "ucat_") {
			t.Errorf("%s: err = %v", name, err)
		}
		if _, err := p.Check(context.Background(), testAccount); err == nil {
			t.Errorf("%s: Check succeeded", name)
		}
	}
	if _, err := newProvider(nil).Check(context.Background(), testAccount); err == nil {
		t.Error("nil secret function accepted")
	}
}

// A failing endpoint is a gap; the rest of the scan is still delivered.
func TestFailingEndpointsBecomeGaps(t *testing.T) {
	routes := realRoutes()
	routes["/1.3/ip_address"] = status(500, "INTERNAL_ERROR")
	routes["/1.3/account/billing/summary/2026-11"] = status(403, "FORBIDDEN")
	routes["/1.3/account/current_network_usage"] = body(`not json`)
	routes["/1.3/server/"+serverUUID+"/stats/cpu/monthly"] = status(404, "SERVER_NOT_FOUND")
	f := newFakeAPI(t, routes)
	var events []provider.Event
	scan, err := testProvider(f).Scan(context.Background(), testAccount, provider.Options{Billed: true, Metrics: "all"}, func(e provider.Event) { events = append(events, e) })
	if err != nil {
		t.Fatal(err)
	}
	// The address list is missing from the totals: a gap that lowers them. The three other calls add no resource
	// and no estimate line, so their gaps are "info" (the totals stay complete) and say what was not read and why.
	want := map[string]model.GapStatus{
		"ip addresses":      model.GapError,
		"billing summary":   model.GapInfo,
		"transfer":          model.GapInfo,
		"server statistics": model.GapInfo,
	}
	if len(scan.Gaps) != len(want) {
		t.Errorf("gaps: %+v", scan.Gaps)
	}
	for scope, status := range want {
		g, ok := gapFor(scan, scope)
		if !ok || g.Status != status || g.Message == "" {
			t.Errorf("gap %q = %+v (found %v), want status %s", scope, g, ok, status)
		}
	}
	if g, _ := gapFor(scan, "ip addresses"); !strings.Contains(g.Message, "GET /1.3/ip_address: HTTP 500 (INTERNAL_ERROR: Example message.)") {
		t.Errorf("gap message: %q", g.Message)
	}
	if g, _ := gapFor(scan, "billing summary"); g.Message != "Billed amounts were not read: access denied, GET /1.3/account/billing/summary/2026-11: HTTP 403 (FORBIDDEN: Example message.); the token has no billing access. The estimate is not affected." {
		t.Errorf("billing gap message: %q", g.Message)
	}
	if g, _ := gapFor(scan, "transfer"); !strings.HasPrefix(g.Message, "The transfer allowance was not read: GET /1.3/account/current_network_usage: ") || !strings.HasSuffix(g.Message, ". The estimate is not affected.") {
		t.Errorf("transfer gap message: %q", g.Message)
	}
	if g, _ := gapFor(scan, "server statistics"); !strings.HasPrefix(g.Message, "Server utilisation was not read completely: statistics of 1 of 1 servers") ||
		!strings.Contains(g.Message, "HTTP 404") || !strings.HasSuffix(g.Message, ". The estimate is not affected.") {
		t.Errorf("statistics gap message: %q", g.Message)
	}
	// Server and storage are still there and priced; the address list is missing.
	if len(scan.Resources) != 2 {
		t.Fatalf("%d resources, want 2", len(scan.Resources))
	}
	srv := find(t, scan.Resources, serverUUID)
	if m, _, ok := srv.Monthly(); !ok || m != 8099616 {
		t.Errorf("server estimate = %d", m)
	}
	if srv.Billed != nil || len(scan.Unseen) != 0 || scan.BilledPeriod != "2026-11" {
		t.Errorf("billing after a 403: billed %+v, %d unseen, period %q", srv.Billed, len(scan.Unseen), scan.BilledPeriod)
	}
	// The address still shows on the server, from the server detail.
	if len(srv.Addresses) != 1 {
		t.Errorf("server addresses: %v", srv.Addresses)
	}
	// Network statistics were read although the CPU call failed.
	if srv.Usage == nil || srv.Usage.CPUAvg != nil || srv.Usage.NetOutGB == nil {
		t.Errorf("usage: %+v", srv.Usage)
	}
	status := map[string]string{}
	for _, e := range events {
		status[e.Scope] = e.Status
	}
	// The scan log still shows the failures as failures.
	if status["upcloud / ip addresses"] != "failed" || status["upcloud / billing summary"] != "denied" ||
		status["upcloud / transfer"] != "failed" || status["upcloud / server statistics"] != "failed" {
		t.Errorf("event status: %v", status)
	}
}

// A failed call that only adds information never lowers the totals: the account name and the resource counters.
// A rejected token on the account call still fails the scan (TestScanUnauthorized).
func TestInformationalCallsAreInfoGaps(t *testing.T) {
	routes := realRoutes()
	routes["/1.3/account"] = status(403, "FORBIDDEN")
	routes["/1.3/account/resource-usage"] = status(500, "INTERNAL_ERROR")
	// Without the counters every list is read.
	for _, p := range []string{"/1.3/gateway", "/1.3/load-balancer", "/1.3/database", "/1.3/object-storage-2", "/1.3/kubernetes", "/1.3/file-storage"} {
		routes[p] = body(`[]`)
	}
	var events []provider.Event
	scan, err := testProvider(newFakeAPI(t, routes)).Scan(context.Background(), testAccount, provider.Options{Billed: true}, func(e provider.Event) { events = append(events, e) })
	if err != nil {
		t.Fatal(err)
	}
	if len(scan.Gaps) != 2 {
		t.Errorf("gaps: %+v", scan.Gaps)
	}
	for scope, msg := range map[string]string{
		"account":        "The account name was not read: access denied, GET /1.3/account: HTTP 403 (FORBIDDEN: Example message.). The estimate is not affected.",
		"resource usage": "The resource counters were not read, so every list was read instead: GET /1.3/account/resource-usage: HTTP 500 (INTERNAL_ERROR: Example message.). The estimate is not affected.",
	} {
		if g, ok := gapFor(scan, scope); !ok || g.Status != model.GapInfo || g.Status.LowersTotal() || g.Message != msg {
			t.Errorf("gap %q = %+v (found %v)", scope, g, ok)
		}
	}
	status := map[string]string{}
	for _, e := range events {
		status[e.Scope] = e.Status
	}
	if status["upcloud / account"] != "denied" || status["upcloud / resource usage"] != "failed" {
		t.Errorf("event status: %v", status)
	}
	// The inventory and the estimate are complete.
	if m, _, ok := find(t, scan.Resources, serverUUID).Monthly(); !ok || m != 8099616 || len(scan.Resources) != 3 || scan.CloudID != "" {
		t.Errorf("estimate %d, %d resources, cloud id %q", m, len(scan.Resources), scan.CloudID)
	}
}

// Without the cluster list CostMap cannot know whether there are worker nodes, so a billed server or storage that
// is not in the inventory is not called deleted. Other kinds still are.
func TestKubernetesListFailureDoesNotCallServersDeleted(t *testing.T) {
	routes := realRoutes()
	routes["/1.3/account/resource-usage"] = body(`{"network_gateways":0,"load_balancers":0,"managed_databases":0,"managed_object_storages":0,"managed_kubernetes":1,"file_storages":0}`)
	routes["/1.3/kubernetes"] = status(500, "INTERNAL_ERROR")
	scan := scanWith(t, newFakeAPI(t, routes), provider.Options{Billed: true})
	if g, ok := gapFor(scan, "kubernetes"); !ok || g.Status != model.GapError {
		t.Fatalf("kubernetes gap: %+v (found %v)", g, ok)
	}
	seen := map[string]int{}
	for _, r := range scan.Unseen {
		seen[r.Kind]++
		switch r.Kind {
		case "upcloud.server", "upcloud.storage":
			if r.State == "deleted" || !strings.HasPrefix(r.NotPricedReason, "In the billing summary but not in the inventory CostMap could read.") {
				t.Errorf("unseen %s: state %q, reason %q", r.Kind, r.State, r.NotPricedReason)
			}
		default:
			if r.State != "deleted" {
				t.Errorf("unseen %s: state %q", r.Kind, r.State)
			}
		}
	}
	if seen["upcloud.server"] != 26 || seen["upcloud.storage"] != 3 || seen["upcloud.database"] != 1 {
		t.Errorf("unseen kinds: %v", seen)
	}
	for _, n := range scan.Notes {
		if strings.Contains(n, "worker nodes") {
			t.Errorf("note about worker nodes without a cluster: %q", n)
		}
	}
}

// Billing amounts that cannot be assigned to a resource are named in the note with the account total.
func TestBillingNoteNamesUnassignedAmounts(t *testing.T) {
	routes := realRoutes()
	routes["/1.3/account/billing/summary/2026-11"] = body(`{"currency":"EUR","total_amount":60.5,
	 "networks":{"bandwidth":{"resources":[{"amount":50,"hours":0,"bandwidth_out":953344}]}},
	 "file_storages":{"file_storage":{"items":{"resources":[{"resource_id":"x","amount":10}]}}},
	 "servers":{"server":{"resources":[{"resource_id":"` + serverUUID + `","amount":0.5,"hours":3}]}}}`)
	scan := scanWith(t, newFakeAPI(t, routes), provider.Options{Billed: true})
	// The header shows the sum of the rows (0.50), so this note is the only place that has the total of the account.
	want := "The billed amount is the sum of the amounts UpCloud's billing summary gives per resource and includes resources deleted this month. " +
		"UpCloud's total for the whole account is €60.50. " +
		"€60.00 of that total is not assigned to a resource in CostMap (billing groups: networks.bandwidth, file_storages.file_storage)."
	found := false
	for _, n := range scan.Notes {
		found = found || n == want
	}
	if !found {
		t.Errorf("notes: %q", scan.Notes)
	}
	// The difference is a note, not a gap: no estimate is affected.
	if len(scan.Gaps) != 0 || len(scan.Unseen) != 0 {
		t.Errorf("gaps %+v, %d unseen", scan.Gaps, len(scan.Unseen))
	}
	if b := find(t, scan.Resources, serverUUID).Billed; b == nil || b.Amount != 500000 {
		t.Errorf("server billed: %+v", b)
	}

	// The real month adds up: the note says what the amount in the header is and does not state it a second time.
	scan = scanWith(t, newFakeAPI(t, realRoutes()), provider.Options{Billed: true})
	found = false
	for _, n := range scan.Notes {
		found = found || n == BilledNote
		if strings.Contains(n, "13.52") || strings.Contains(n, "Billed so far") {
			t.Errorf("a note repeats the billed amount of the header: %q", n)
		}
	}
	if !found {
		t.Errorf("notes of a month that adds up lack %q: %q", BilledNote, scan.Notes)
	}
}

func TestPriceListFailure(t *testing.T) {
	routes := realRoutes()
	routes["/1.3/price"] = status(500, "INTERNAL_ERROR")
	routes["/1.3/account/resource-usage"] = status(500, "INTERNAL_ERROR")
	routes["/1.3/server/"+serverUUID] = status(500, "INTERNAL_ERROR")
	f := newFakeAPI(t, routes)
	scan := scanWith(t, f, provider.Options{Billed: true})
	for _, scope := range []string{"prices", "resource usage", "server details"} {
		if _, ok := gapFor(scan, scope); !ok {
			t.Errorf("no gap for %q: %+v", scope, scan.Gaps)
		}
	}
	srv := find(t, scan.Resources, serverUUID)
	if srv.NotPricedReason != "The UpCloud price list could not be read." || len(srv.Lines) != 0 {
		t.Errorf("server: %+v", srv)
	}
	// Billing still works and gives the currency.
	if scan.Currency != "EUR" || srv.Billed == nil || srv.Billed.Amount != 7770100 || scan.PriceDate != "" {
		t.Errorf("currency %q, billed %+v", scan.Currency, srv.Billed)
	}
	// Without the server detail the storage is not linked, but still included in a plan.
	st := find(t, scan.Resources, storageUUID)
	if len(st.AttachedTo) != 0 || st.Lines[0].Basis != model.BasisIncluded || !strings.Contains(st.Lines[0].Note, "its server") {
		t.Errorf("storage: %+v", st)
	}
	// Without resource-usage every list is read.
	paths := f.paths()
	for _, p := range []string{"/1.3/network", "/1.3/router", "/1.3/gateway", "/1.3/load-balancer", "/1.3/database", "/1.3/object-storage-2", "/1.3/kubernetes", "/1.3/file-storage"} {
		if paths[p] == 0 {
			t.Errorf("%s was not called", p)
		}
	}
	// Shared networks and UpCloud's own routers are not resources of the account.
	for _, r := range scan.Resources {
		if r.Kind == "upcloud.network" || r.Kind == "upcloud.router" {
			t.Errorf("unexpected resource %+v", r)
		}
	}
}

func TestNothingReachable(t *testing.T) {
	routes := map[string]any{}
	for p := range realRoutes() {
		routes[p] = status(500, "INTERNAL_ERROR")
	}
	f := newFakeAPI(t, routes)
	scan, err := testProvider(f).Scan(context.Background(), testAccount, provider.Options{Billed: true}, nil)
	if scan != nil || err == nil || !strings.Contains(err.Error(), "no API call succeeded") {
		t.Errorf("Scan = %v, %v", scan, err)
	}
}

func TestScanCancelled(t *testing.T) {
	f := newFakeAPI(t, realRoutes())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	scan, err := testProvider(f).Scan(ctx, testAccount, provider.Options{Billed: true}, nil)
	if scan != nil || !errors.Is(err, context.Canceled) {
		t.Errorf("Scan = %v, %v", scan, err)
	}
}

// managedRoutes is an account that uses every managed service, built from UpCloud's documentation examples.
func managedRoutes() map[string]any {
	const cluster = "3faaaaaa-bbbb-4ccc-8ddd-00000000000c"
	return map[string]any{
		"/1.3/account": "account.json",
		"/1.3/account/resource-usage": body(`{"cores":0,"networks":1,"routers":1,"network_gateways":1,"load_balancers":1,
			"managed_databases":1,"managed_object_storages":1,"managed_kubernetes":2,"file_storages":1,
			"managed_container_registries":2,"managed_inferences":0,"network_peerings":null}`),
		"/1.3/server":          body(`{"servers":{"server":[]}}`),
		"/1.3/storage/private": "docexample_storage_list_with_backup.json",
		"/1.3/ip_address":      "docexample_ip_address_list_floating.json",
		"/1.3/network": body(`{"networks":{"network":[
			{"uuid":"03aaaaaa-bbbb-4ccc-8ddd-000000000015","name":"example-name-3","type":"private","zone":"de-fra1","router":"04aaaaaa-bbbb-4ccc-8ddd-0000000000aa",
			 "ip_networks":{"ip_network":[{"address":"192.0.2.160/27","family":"IPv4"}]},"labels":[{"key":"env","value":"prod"},{"key":"password","value":"hunter2"}]},
			{"uuid":"03aaaaaa-bbbb-4ccc-8ddd-000000000003","name":"Public","type":"public","zone":"fi-hel1"},
			{"uuid":"03aaaaaa-bbbb-4ccc-8ddd-00000000000c","name":"Utility","type":"utility","zone":"fi-hel1"}]}}`),
		"/1.3/router": body(`{"routers":{"router":[
			{"uuid":"04aaaaaa-bbbb-4ccc-8ddd-0000000000aa","name":"my router","type":"normal","attached_networks":{"network":[{"uuid":"03aaaaaa-bbbb-4ccc-8ddd-000000000015"}]}},
			{"uuid":"04aaaaaa-bbbb-4ccc-8ddd-00000000000b","name":"Utility network router for zone de-fra1","type":"service"}]}}`),
		"/1.3/gateway":          "docexample_gateway_list.json",
		"/1.3/load-balancer":    "docexample_load_balancer_list.json",
		"/1.3/database":         "docexample_database_list.json",
		"/1.3/object-storage-2": "docexample_object_storage_list.json",
		"/1.3/kubernetes":       "docexample_kubernetes_list.json",
		"/1.3/kubernetes/" + cluster + "/node-groups": "docexample_kubernetes_node_groups.json",
		"/1.3/file-storage":                           "docexample_file_storage_list.json",
		"/1.3/plan":                                   "plan.json",
		"/1.3/price":                                  "price_fi-hel1_de-fra1.json",
		"/1.3/account/billing/summary/2026-11":        "docexample_billing_summary.json",
		"/1.3/account/current_network_usage":          "current_network_usage.json",
	}
}

func TestScanManagedServices(t *testing.T) {
	f := newFakeAPI(t, managedRoutes())
	scan := scanWith(t, f, provider.Options{Billed: true, Metrics: "all"})
	rs := scan.Resources
	const cluster = "3faaaaaa-bbbb-4ccc-8ddd-00000000000c"

	// Gateway "production" in fi-hel1: 13.8888 / 100 x 720 = 99.99936.
	gw := find(t, rs, "10aaaaaa-bbbb-4ccc-8ddd-000000000003")
	if m, _, ok := gw.Monthly(); !ok || m != 99999360 || gw.Kind != "upcloud.gateway" || gw.Category != model.Network ||
		gw.Name != "example-gateway" || gw.State != "running" || gw.Type != "production" || gw.Attrs["features"] != "nat, vpn" ||
		len(gw.Addresses) != 1 || gw.Created == nil {
		t.Errorf("gateway: %+v", gw)
	}
	// File storage 250 GiB lies in fi-hel2, which the served price list does not have: not priced, with the reason.
	fs := find(t, rs, "17aaaaaa-bbbb-4ccc-8ddd-00000000000e")
	if fs.NotPricedReason != "The UpCloud price list has no prices for zone fi-hel2." || len(fs.Lines) != 0 || fs.Category != model.Storage {
		t.Errorf("file storage: %+v", fs)
	}
	// Object storage: 32414921734 bytes = 30.189 GiB = 1 step: 0.6944 / 100 x 720 = 4.99968. It has a region, no zone.
	obj := find(t, rs, "12aaaaaa-bbbb-4ccc-8ddd-000000000009")
	if m, _, ok := obj.Monthly(); !ok || m != 4999680 || obj.Region != "europe-1" || obj.Attrs["stored_gib"] != "30.189" || obj.Attrs["objects"] != "310499" {
		t.Errorf("object storage: %+v", obj)
	}
	// Private network and the user's router are free; shared networks and service routers are not listed.
	nw := find(t, rs, "03aaaaaa-bbbb-4ccc-8ddd-000000000015")
	if nw.Lines[0].Basis != model.BasisFree || nw.Attrs["cidr"] != "192.0.2.160/27" || len(nw.Tags) != 1 || nw.Tags["env"] != "prod" {
		t.Errorf("network: %+v", nw)
	}
	if r := find(t, rs, "04aaaaaa-bbbb-4ccc-8ddd-0000000000aa"); r.Lines[0].Basis != model.BasisFree || r.Kind != "upcloud.router" {
		t.Errorf("router: %+v", r)
	}
	count := map[string]int{}
	for _, r := range rs {
		count[r.Kind]++
	}
	want := map[string]int{
		"upcloud.gateway": 1, "upcloud.loadbalancer": 1, "upcloud.database": 1, "upcloud.objectstorage": 1,
		"upcloud.kubernetes": 1, "upcloud.kubernetes.nodegroup": 2, "upcloud.filestorage": 1,
		"upcloud.network": 1, "upcloud.router": 1,
		"upcloud.storage": 2, "upcloud.backup": 1, "upcloud.template": 1, "upcloud.ip": 6,
	}
	for k, n := range want {
		if count[k] != n {
			t.Errorf("%d resources of kind %s, want %d", count[k], k, n)
		}
	}
	if len(count) != len(want) {
		t.Errorf("kinds: %v", count)
	}

	// The documentation example lists two clusters with the same uuid: the second is dropped and reported.
	if g, ok := gapFor(scan, "inventory"); !ok || g.Status != model.GapPartial {
		t.Errorf("no gap for the duplicate cluster: %+v", scan.Gaps)
	}
	// Node groups come from the dedicated call (2 groups), not from the copy in the cluster list (1 group).
	// The cluster is in fi-hel2 (no prices served), so they are not priced; they are attached to the cluster.
	ng := find(t, rs, "node-group/"+cluster+"/example-node-group-2")
	if ng.Attrs["nodes"] != "9" || len(ng.AttachedTo) != 1 || ng.AttachedTo[0] != cluster || ng.NotPricedReason == "" || ng.Category != model.Compute {
		t.Errorf("node group: %+v", ng)
	}

	// Database: the connection string, password and users of the API answer are not kept.
	out, _ := json.Marshal(scan)
	for _, secret := range []string{"REDACTED", "service_uri", "upadmin", "hunter2", "ssh-rsa", "connection_uri"} {
		if strings.Contains(string(out), secret) {
			t.Errorf("the scan contains %q", secret)
		}
	}

	// Services that exist but are not scanned are gaps.
	if g, ok := gapFor(scan, "container registries"); !ok || g.Status != model.GapSkipped || !strings.Contains(g.Message, "2 container registries") {
		t.Errorf("container registry gap: %+v", scan.Gaps)
	}
	if _, ok := gapFor(scan, "managed inference services"); ok {
		t.Error("gap for a service with a zero counter")
	}

	// Billing: nothing matches the inventory. With clusters in the account an unmatched server is not called deleted.
	if len(scan.Unseen) != 4 {
		t.Fatalf("%d unseen, want 4", len(scan.Unseen))
	}
	for _, r := range scan.Unseen {
		switch r.Kind {
		case "upcloud.server":
			if r.State == "deleted" || !strings.HasPrefix(r.NotPricedReason, "In the billing summary but not in the inventory") {
				t.Errorf("unseen server: %+v", r)
			}
		case "upcloud.database", "upcloud.objectstorage":
			if r.State != "deleted" {
				t.Errorf("unseen %s: %+v", r.Kind, r)
			}
		default:
			t.Errorf("unexpected unseen kind %s", r.Kind)
		}
	}
	// A server with a plan change has one entry with the summed amount: 16.10386 EUR, 430 hours, newest plan.
	u := find(t, scan.Unseen, "00aaaaaa-bbbb-4ccc-8ddd-00000000001e")
	if u.Billed.Amount != 16103860 || u.Billed.Hours != 430 || u.Type != "4xCPU-8GB" || u.Region != "fi-hel2" {
		t.Errorf("unseen server with plan change: %+v billed %+v", u, u.Billed)
	}
	if u := find(t, scan.Unseen, "12aaaaaa-bbbb-4ccc-8ddd-00000000001c"); u.Attrs["size_gib"] != "500" {
		t.Errorf("unseen object storage: %+v", u)
	}
	// Prices are asked for the zones in use.
	for _, r := range f.requests() {
		if r.Path == "/1.3/price" && !strings.Contains(r.Query, "zone=de-fra1") {
			t.Errorf("price query: %q", r.Query)
		}
		if strings.Contains(r.Path, "/stats/") {
			t.Errorf("statistics call without servers: %s", r.Path)
		}
	}
}

// Address rules, with the documentation example: utility addresses are free, an IPv4 that is part of a plan is
// included, IPv6 is free, floating addresses without part_of_plan are priced even when detached.
func TestScanAddresses(t *testing.T) {
	f := newFakeAPI(t, managedRoutes())
	scan := scanWith(t, f, provider.Options{})
	type want struct {
		basis  model.Basis
		amount model.Micros
		reason bool
	}
	wants := map[string]want{
		"ip/192.0.2.16": {basis: model.BasisFree},
		"ip/192.0.2.17": {basis: model.BasisFree},
		"ip/x.x.x.x":    {basis: model.BasisIncluded},
		"ip/xxxx:xxxx:xxxx:xxxx:xxxx:xxxx:xxxx:xxxx": {basis: model.BasisFree},
		// nl-ams1 is not in the served price list.
		"ip/y.y.y.y": {reason: true},
		"ip/z.z.z.z": {reason: true},
	}
	for id, w := range wants {
		r := find(t, scan.Resources, id)
		if w.reason {
			if r.NotPricedReason == "" || len(r.Lines) != 0 {
				t.Errorf("%s: %+v", id, r)
			}
			continue
		}
		if len(r.Lines) != 1 || r.Lines[0].Basis != w.basis || r.Lines[0].Amount != w.amount {
			t.Errorf("%s: %+v", id, r.Lines)
		}
	}
	if r := find(t, scan.Resources, "ip/z.z.z.z"); r.Attrs["delegated"] != "yes" || r.Attrs["floating"] != "yes" || r.State != "detached" {
		t.Errorf("delegated floating address: %+v", r)
	}
	// Storage documentation example: hdd 10 GiB in uk-lon1 (no prices served), backup, included disk; the public
	// template of the example is listed as a custom image because /storage/private only returns own storages.
	if r := find(t, scan.Resources, "01aaaaaa-bbbb-4ccc-8ddd-000000000011"); r.Lines[0].Basis != model.BasisIncluded || !strings.Contains(r.Lines[0].Note, "its server") {
		t.Errorf("included storage without a known server: %+v", r)
	}
	if r := find(t, scan.Resources, "01aaaaaa-bbbb-4ccc-8ddd-000000000010"); r.Kind != "upcloud.backup" || len(r.AttachedTo) != 1 || r.AttachedTo[0] != "01aaaaaa-bbbb-4ccc-8ddd-00000000000f" {
		t.Errorf("backup: %+v", r)
	}
}

func TestPagination(t *testing.T) {
	routes := managedRoutes()
	var queries []string
	routes["/1.3/gateway"] = func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.RawQuery)
		if r.URL.Query().Get("limit") != "100" {
			w.WriteHeader(400)
			w.Write(fixture(t, "error_validation_problem.json"))
			return
		}
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		const total = 230
		var items []string
		for i := offset; i < total && i < offset+100; i++ {
			items = append(items, fmt.Sprintf(`{"uuid":"10aaaaaa-bbbb-4ccc-8ddd-%012d","name":"gw-%d","plan":"development","zone":"fi-hel1"}`, i, i))
		}
		w.Write([]byte("[" + strings.Join(items, ",") + "]"))
	}
	// Servers are paged too: 100 on the first page, 1 on the second. No detail routes: every detail call fails.
	routes["/1.3/server"] = func(w http.ResponseWriter, r *http.Request) {
		var items []string
		n := 100
		if r.URL.Query().Get("offset") == "100" {
			n = 1
		}
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		for i := 0; i < n; i++ {
			items = append(items, fmt.Sprintf(`{"uuid":"00aaaaaa-bbbb-4ccc-8ddd-%012d","plan":"DEV-1xCPU-1GB","zone":"fi-hel1","state":"started"}`, offset+i))
		}
		w.Write([]byte(`{"servers":{"server":[` + strings.Join(items, ",") + `]}}`))
	}
	f := newFakeAPI(t, routes)
	scan := scanWith(t, f, provider.Options{})
	gateways, servers := 0, 0
	var gwTotal, srvTotal model.Micros
	for _, r := range scan.Resources {
		m, _, _ := r.Monthly()
		switch r.Kind {
		case "upcloud.gateway":
			gateways++
			gwTotal += m
		case "upcloud.server":
			servers++
			srvTotal += m
		}
	}
	// 230 x 2.0833 / 100 x 720 = 230 x 14.99976; 101 x 0.6696 / 100 x 672 = 101 x 4.499712
	if gateways != 230 || gwTotal != 230*14999760 {
		t.Errorf("%d gateways, total %d", gateways, gwTotal)
	}
	if servers != 101 || srvTotal != 101*4499712 {
		t.Errorf("%d servers, total %d", servers, srvTotal)
	}
	if strings.Join(queries, " ") != "limit=100&offset=0 limit=100&offset=100 limit=100&offset=200" {
		t.Errorf("gateway queries: %v", queries)
	}
	if g, ok := gapFor(scan, "server details"); !ok || g.Status != model.GapError || !strings.Contains(g.Message, "details of 101 of 101 servers") {
		t.Errorf("server detail gap: %+v", g)
	}
}

// A list that fails on its second page keeps the first page and is reported as partial.
func TestPaginationPartial(t *testing.T) {
	routes := managedRoutes()
	routes["/1.3/database"] = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("offset") != "0" {
			status(500, "INTERNAL_ERROR")(w, r)
			return
		}
		var items []string
		for i := 0; i < 100; i++ {
			items = append(items, fmt.Sprintf(`{"uuid":"09aaaaaa-bbbb-4ccc-8ddd-%012d","plan":"1x1xCPU-2GB-25GB","type":"pg","zone":"de-fra1"}`, i))
		}
		w.Write([]byte("[" + strings.Join(items, ",") + "]"))
	}
	f := newFakeAPI(t, routes)
	scan := scanWith(t, f, provider.Options{Billed: true})
	dbs := 0
	for _, r := range scan.Resources {
		if r.Kind == "upcloud.database" {
			dbs++
			// 4.1666 / 100 x 720 = 29.99952
			if m, _, ok := r.Monthly(); !ok || m != 29999520 {
				t.Fatalf("database estimate = %d", m)
			}
		}
	}
	if g, ok := gapFor(scan, "databases"); dbs != 100 || !ok || g.Status != model.GapPartial {
		t.Errorf("%d databases, gap %+v", dbs, g)
	}
	// The database list is incomplete, so an unmatched billing entry is not called deleted.
	for _, r := range scan.Unseen {
		if r.Kind == "upcloud.database" && r.State == "deleted" {
			t.Errorf("unseen database called deleted although the list is partial")
		}
	}
}

func TestEmptyAccount(t *testing.T) {
	empty := body(`[]`)
	routes := map[string]any{
		"/1.3/account":                         "account.json",
		"/1.3/account/resource-usage":          body(`{}`),
		"/1.3/server":                          body(`{"servers":{"server":[]}}`),
		"/1.3/storage/private":                 "storage_backup_list_empty.json",
		"/1.3/ip_address":                      body(`{"ip_addresses":{"ip_address":[]}}`),
		"/1.3/network":                         "network_list_sample.json",
		"/1.3/router":                          "router_list.json",
		"/1.3/gateway":                         empty,
		"/1.3/load-balancer":                   empty,
		"/1.3/database":                        empty,
		"/1.3/object-storage-2":                empty,
		"/1.3/kubernetes":                      empty,
		"/1.3/file-storage":                    empty,
		"/1.3/price":                           "price_fi-hel1_de-fra1.json",
		"/1.3/account/billing/summary/2026-11": "billing_summary_empty_month.json",
		"/1.3/account/current_network_usage":   "current_network_usage.json",
	}
	f := newFakeAPI(t, routes)
	scan := scanWith(t, f, provider.Options{Billed: true, Metrics: "all"})
	if len(scan.Resources) != 0 || len(scan.Unseen) != 0 || len(scan.Gaps) != 0 || scan.BilledPeriod != "2026-11" {
		t.Errorf("scan: %d resources, %d unseen, gaps %+v", len(scan.Resources), len(scan.Unseen), scan.Gaps)
	}
	// An empty month gives no currency, so the price list is read (without a zone filter) to learn it.
	if scan.Currency != "EUR" {
		t.Errorf("currency = %q", scan.Currency)
	}
	for _, r := range f.requests() {
		if r.Path == "/1.3/price" && r.Query != "" {
			t.Errorf("price query = %q", r.Query)
		}
	}
}

func TestCurrencyComesFromThePriceList(t *testing.T) {
	routes := realRoutes()
	usd := strings.Replace(string(fixture(t, "price_fi-hel1_de-fra1.json")), `"currency": "EUR"`, `"currency": "USD"`, 1)
	if !strings.Contains(usd, `"USD"`) {
		t.Fatal("could not rewrite the currency of the price fixture")
	}
	routes["/1.3/price"] = body(usd)
	scan := scanWith(t, newFakeAPI(t, routes), provider.Options{})
	if scan.Currency != "USD" {
		t.Fatalf("currency = %q", scan.Currency)
	}
	for _, r := range scan.Resources {
		for _, l := range r.Lines {
			if l.Currency != "USD" || strings.Contains(l.Formula, "EUR") {
				t.Errorf("%s: line %+v", r.ID, l)
			}
		}
	}
}
