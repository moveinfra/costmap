package upcloud

import (
	"strings"
	"testing"

	"github.com/moveinfra/costmap/internal/model"
)

// Every expected amount below is computed by hand from the price fixture:
// amount = quantity / amount_unit x price / 100 x hours, in EUR, written in micro-EUR.
func TestFormulas(t *testing.T) {
	const fi, de = "fi-hel1", "de-fra1"
	inv := &inventory{
		servers: []server{
			// 1.2053 / 100 x 672 = 8.099616
			{UUID: "s-fixed", Title: "fixed", Zone: fi, State: "started", Plan: "1xCPU-1GB", CoreNumber: n(1), MemoryAmount: n(1024), SimpleBackup: "no"},
			// plan 1.2351 / 100 x 672 = 8.299872; backup 0.247 / 100 x 672 = 1.65984
			{UUID: "s-backup", Title: "backup", Zone: de, State: "started", Plan: "1xCPU-1GB", SimpleBackup: "0100,dailies",
				StorageDevices: struct {
					Device []storageDevice `json:"storage_device"`
				}{[]storageDevice{{Storage: "d-extra"}, {Storage: "d-plan", PartOfPlan: true}}}},
			// cores 2 x 1.24 / 100 x 720 = 17.856; memory 4096 / 256 x 0.34 / 100 x 720 = 39.168
			{UUID: "s-custom", Title: "custom", Zone: fi, State: "started", Plan: "custom", CoreNumber: n(2), MemoryAmount: n(4096),
				PlanIPv4Bytes: n(2 * gib)},
			{UUID: "s-custom-stopped", Zone: de, State: "stopped", Plan: "custom", CoreNumber: n(2), MemoryAmount: n(4096)},
			// 4.7619 / 100 x 672 = 31.999968
			{UUID: "s-cn", Zone: fi, State: "started", Plan: "CLOUDNATIVE-4xCPU-8GB"},
			{UUID: "s-cn-stopped", Zone: fi, State: "stopped", Plan: "CLOUDNATIVE-4xCPU-8GB"},
			// 58.0357 / 100 x 720 = 417.85704 (GPU: no cap documented)
			{UUID: "s-gpu", Zone: fi, State: "started", Plan: "GPU-8xCPU-64GB-1xL4"},
			// 0.4464 / 100 x 672 = 2.999808, billed while stopped (documented)
			{UUID: "s-starter-stopped", Zone: fi, State: "stopped", Plan: "STARTER-1xCPU-1GB"},
			// 0.6696 / 100 x 672 = 4.499712, billed while stopped (assumption)
			{UUID: "s-dev-stopped", Zone: fi, State: "stopped", Plan: "DEV-1xCPU-1GB"},
			// licence 2 cores x 1.8889 / 100 x 720 = 27.20016
			{UUID: "s-windows", Zone: fi, State: "started", Plan: "PREMIUM-2xCPU-4GB", CoreNumber: n(2), License: n(1.8889), SimpleBackup: "0430,weeklies"},
			{UUID: "s-unknown-plan", Zone: fi, State: "started", Plan: "NO-SUCH-PLAN"},
			{UUID: "s-unknown-zone", Zone: "xx-new1", State: "started", Plan: "1xCPU-1GB"},
		},
		storages: []storage{
			// 50 x 0.031 / 100 x 720 = 11.16; Simple Backup extra (de-fra1 dailies) 50 x 0.0069 / 100 x 720 = 2.484
			{UUID: "d-extra", Type: "normal", Tier: "maxiops", Size: n(50), Zone: de},
			{UUID: "d-plan", Type: "normal", Tier: "maxiops", Size: n(25), Zone: de, PartOfPlan: true},
			// 10 x 0.0159 / 100 x 720 = 1.1448
			{UUID: "d-standard", Type: "normal", Tier: "standard", Size: n(10), Zone: fi},
			// 100 x 0.0139 / 100 x 720 = 10.008
			{UUID: "d-hdd", Type: "normal", Tier: "hdd", Size: n(100), Zone: fi},
			// 10 x 0.0078 / 100 x 720 = 0.5616
			{UUID: "b-ondemand", Type: "backup", Size: n(10), Zone: fi, Origin: "d-standard"},
			// 50 x 0.0078 / 100 x 720 = 2.808, upper bound: the origin's server has Simple Backup
			{UUID: "b-simple", Type: "backup", Size: n(50), Zone: de, Origin: "d-extra"},
			// 5 x 0.0458 / 100 x 720 = 1.6488
			{UUID: "t-image", Type: "template", Size: n(5), Zone: fi},
			{UUID: "d-notier", Type: "normal", Size: n(5), Zone: fi},
			{UUID: "c-cdrom", Type: "cdrom", Size: n(1), Zone: fi},
		},
		ips: []ipAddress{
			{Address: "203.0.113.20", Access: "public", Family: "IPv4", PartOfPlan: true, Server: "s-fixed", Zone: fi},
			// 0.4812 / 100 x 720 = 3.46464
			{Address: "203.0.113.21", Access: "public", Family: "IPv4", Server: "s-cn", Zone: fi},
			{Address: "203.0.113.22", Access: "public", Family: "IPv4", Floating: true, Zone: de},
			{Address: "2001:db8::1", Access: "public", Family: "IPv6", Server: "s-fixed", Zone: fi},
			{Address: "192.0.2.5", Access: "utility", Family: "IPv4", Server: "s-fixed", Zone: fi},
		},
		networks: []network{{UUID: "n-1", Name: "net", Type: "private", Zone: fi}},
		routers:  []router{{UUID: "r-1", Name: "router", Type: "normal"}},
		// 13.8888 / 100 x 720 = 99.99936
		gateways: []gateway{{UUID: "g-1", Name: "gw", Plan: "production", Zone: fi}, {UUID: "g-2", Plan: "essentials", Zone: fi}},
		// 1.3888 / 100 x 720 = 9.99936
		lbs: []loadBalancer{{UUID: "l-1", Name: "lb", Plan: "development", Zone: de}},
		databases: []database{
			// 13.8888 / 100 x 720 = 99.99936
			{UUID: "db-pg", Plan: "2x2xCPU-4GB-50GB", Type: "pg", Zone: de, AdditionalDiskSpaceGiB: n(100)},
			// managed_database_valkey_1x1xCPU-2GB
			{UUID: "db-valkey", Plan: "1x1xCPU-2GB", Type: "valkey", Zone: fi},
			{UUID: "db-rdb", Plan: "rdb.development.1CPU-1GB", Type: "pg", Zone: fi},
			{UUID: "db-other", Plan: "1x1xCPU-2GB-25GB", Type: "kafka", Zone: fi},
			{UUID: "db-noplan", Type: "pg", Zone: fi},
			{UUID: "db-noengine", Plan: "1x1xCPU-2GB-25GB", Zone: fi},
			{UUID: "db-nothing", Zone: fi},
		},
		objects: []objectStorage{
			// 1 step: 0.6944 / 100 x 720 = 4.99968
			{UUID: "o-small", Region: "europe-1", Usage: &struct {
				TotalSizeBytes number `json:"total_size_bytes"`
				TotalObjects   number `json:"total_objects"`
			}{TotalSizeBytes: n(32414921734)}},
			// 600 GiB = 3 steps: 3 x 0.6944 / 100 x 720 = 14.99904
			{UUID: "o-big", Region: "europe-2", Usage: &struct {
				TotalSizeBytes number `json:"total_size_bytes"`
				TotalObjects   number `json:"total_objects"`
			}{TotalSizeBytes: n(600 * gib)}},
			{UUID: "o-nousage", Region: "europe-1"},
		},
		clusters: []cluster{
			// control plane 8.3333 / 100 x 720 = 59.99976
			{UUID: "k-prod", Name: "prod", Plan: "prod-md-ha", Zone: fi, NodeGroups: []nodeGroup{
				// 3 x 9.6726 / 100 x 672 = 194.999616 (upper bound)
				{Name: "gp", Count: n(3), Plan: "4xCPU-8GB"},
				// nodes 2 x 4.7619 / 100 x 672 = 63.999936; storage 2 x 50 x 0.031 / 100 x 720 = 22.32 (upper bounds)
				{Name: "cn", Count: n(2), Plan: "CLOUDNATIVE-4xCPU-8GB", CloudNativePlan: &nodeStorage{StorageSize: n(50), StorageTier: "maxiops"}},
				{Name: "flex", Count: n(1), Plan: "custom"},
			}},
			{UUID: "k-dev", Name: "dev", Plan: "dev-md", Zone: de},
		},
		// 250 x 0.0208 / 100 x 720 = 37.44
		fileStorages: []fileStorage{{UUID: "f-1", Name: "files", Zone: fi, SizeGiB: n(250)}},
	}
	rs, dropped := build(inv, newPricer(testBook(t), ""), nil)
	if dropped != 0 {
		t.Fatalf("dropped = %d", dropped)
	}

	type want struct {
		id      string
		monthly model.Micros // expected Monthly(); -1 = no list line (ok false)
		upTo    model.Micros
	}
	wants := []want{
		{"s-fixed", 8099616, 0},
		{"s-backup", 8299872 + 1659840, 0},
		{"s-custom", 17856000 + 39168000, 0},
		{"s-custom-stopped", 0, 0},
		{"s-cn", 31999968, 0},
		{"s-cn-stopped", 0, 0},
		{"s-gpu", 417857040, 0},
		{"s-starter-stopped", 2999808, 0},
		{"s-dev-stopped", 4499712, 0},
		// plan 3.869 / 100 x 672 = 25.99968; backup weeklies 1.5476 / 100 x 672 = 10.399872; licence 27.20016
		{"s-windows", 25999680 + 10399872 + 27200160, 0},
		{"s-unknown-plan", -1, 0},
		{"s-unknown-zone", -1, 0},
		{"d-extra", 11160000 + 2484000, 0},
		{"d-plan", -1, 0},
		{"d-standard", 1144800, 0},
		{"d-hdd", 10008000, 0},
		{"b-ondemand", 561600, 0},
		{"b-simple", -1, 2808000},
		{"t-image", 1648800, 0},
		{"d-notier", -1, 0},
		{"c-cdrom", -1, 0},
		{"ip/203.0.113.20", -1, 0},
		{"ip/203.0.113.21", 3464640, 0},
		{"ip/203.0.113.22", 3464640, 0},
		{"ip/2001:db8::1", -1, 0},
		{"ip/192.0.2.5", -1, 0},
		{"n-1", -1, 0},
		{"r-1", -1, 0},
		{"g-1", 99999360, 0},
		{"g-2", -1, 0},
		{"l-1", 9999360, 0},
		{"db-pg", 99999360, 0},
		// 6.9444 / 100 x 720 = 49.99968
		{"db-valkey", 49999680, 0},
		{"db-rdb", -1, 0},
		{"db-other", -1, 0},
		{"db-noplan", -1, 0},
		{"db-noengine", -1, 0},
		{"db-nothing", -1, 0},
		{"o-small", 4999680, 0},
		{"o-big", 14999040, 0},
		{"o-nousage", 4999680, 0},
		{"k-prod", 59999760, 0},
		{"k-dev", -1, 0},
		{"node-group/k-prod/gp", -1, 194999616},
		{"node-group/k-prod/cn", -1, 63999936 + 22320000},
		{"node-group/k-prod/flex", -1, 0},
		{"f-1", 37440000, 0},
	}
	if len(rs) != len(wants) {
		t.Errorf("%d resources, want %d", len(rs), len(wants))
	}
	for _, w := range wants {
		r := find(t, rs, w.id)
		got, cur, ok := r.Monthly()
		if w.monthly < 0 {
			if ok {
				t.Errorf("%s: Monthly() = %d, want no priced line", w.id, got)
			}
		} else if !ok || got != w.monthly || cur != "EUR" {
			t.Errorf("%s: Monthly() = %d %q ok=%v, want %d EUR", w.id, got, cur, ok, w.monthly)
		}
		if up, _ := r.UpTo(); up != w.upTo {
			t.Errorf("%s: UpTo() = %d, want %d", w.id, up, w.upTo)
		}
		if r.Provider != "upcloud" || r.Kind == "" || r.KindLabel == "" || r.Category == "" {
			t.Errorf("%s: incomplete resource %+v", w.id, r)
		}
		// Never a silent zero: a resource has lines or a reason, never both list lines and a reason.
		if r.NotPricedReason == "" && len(r.Lines) == 0 {
			t.Errorf("%s: no lines and no reason", w.id)
		}
		if r.NotPricedReason != "" && len(r.Lines) != 0 {
			t.Errorf("%s: not priced but has lines", w.id)
		}
		for _, l := range r.Lines {
			if l.Basis == "" || l.Formula == "" || l.Source == "" || l.Currency != "EUR" {
				t.Errorf("%s: line %q lacks basis, formula, source or currency: %+v", w.id, l.Component, l)
			}
			if (l.Basis == model.BasisFree || l.Basis == model.BasisIncluded || l.Basis == model.BasisNone) && l.Amount != 0 {
				t.Errorf("%s: line %q has basis %s and amount %d", w.id, l.Component, l.Basis, l.Amount)
			}
		}
	}

	// Hours: 672 for capped plans and their backup add-on, 720 otherwise.
	for _, c := range []struct {
		id, component string
		hours         float64
	}{
		{"s-fixed", "Server plan", 672}, {"s-backup", "Simple Backup", 672}, {"s-cn", "Server plan", 672},
		{"s-gpu", "Server plan", 720}, {"s-custom", "CPU cores", 720}, {"s-custom", "Memory", 720},
		{"s-windows", "Operating system licence", 720}, {"d-extra", "Storage", 720}, {"d-extra", "Simple Backup", 720},
		{"ip/203.0.113.21", "Public IPv4", 720}, {"g-1", "Gateway", 720}, {"db-pg", "Database plan", 720},
		{"o-big", "Object storage", 720}, {"f-1", "File storage", 720}, {"k-prod", "Control plane", 720},
		{"node-group/k-prod/gp", "Worker nodes", 672}, {"node-group/k-prod/cn", "Node storage", 720},
	} {
		l := lineOf(t, find(t, rs, c.id), c.component)
		if l.Hours != c.hours {
			t.Errorf("%s %s: hours = %v, want %v", c.id, c.component, l.Hours, c.hours)
		}
	}

	// Details of single lines.
	l := lineOf(t, find(t, rs, "s-fixed"), "Server plan")
	if l.Formula != "1 server x €0.012053/h x 672 h" || l.UnitPrice != 0.012053 || l.Basis != model.BasisList ||
		!strings.Contains(l.Source, "server_plan_1xCPU-1GB, zone fi-hel1") || l.PriceDate != "2026-11-29" {
		t.Errorf("server plan line: %+v", l)
	}
	l = lineOf(t, find(t, rs, "s-custom"), "Memory")
	if l.Formula != "4096 MB / 256 x €0.0034/h x 720 h" {
		t.Errorf("memory formula: %q", l.Formula)
	}
	if l := lineOf(t, find(t, rs, "s-custom"), "Public outbound transfer"); l.Basis != model.BasisNone || l.Quantity != 2 {
		t.Errorf("flexible server transfer line: %+v", l)
	}
	for _, id := range []string{"s-cn-stopped", "s-custom-stopped"} {
		for _, l := range find(t, rs, id).Lines {
			if l.Basis == model.BasisList && (l.Quantity != 0 || !strings.Contains(l.Note, "Stopped") || !strings.Contains(l.Formula, "stopped, not billed")) {
				t.Errorf("%s: stopped line %+v", id, l)
			}
		}
	}
	if l := lineOf(t, find(t, rs, "s-starter-stopped"), "Server plan"); !strings.Contains(l.Note, "billed at the full price") {
		t.Errorf("starter stopped note: %q", l.Note)
	}
	if l := lineOf(t, find(t, rs, "s-dev-stopped"), "Server plan"); !strings.Contains(l.Note, "Assumption") {
		t.Errorf("developer stopped note: %q", l.Note)
	}
	if l := lineOf(t, find(t, rs, "s-gpu"), "Server plan"); !strings.Contains(l.Note, "not verified") {
		t.Errorf("gpu note: %q", l.Note)
	}
	if r := find(t, rs, "s-unknown-zone"); !strings.Contains(r.NotPricedReason, "no prices for zone xx-new1") {
		t.Errorf("unknown zone reason: %q", r.NotPricedReason)
	}
	if r := find(t, rs, "s-unknown-plan"); !strings.Contains(r.NotPricedReason, "server_plan_NO-SUCH-PLAN") {
		t.Errorf("unknown plan reason: %q", r.NotPricedReason)
	}
	if r := find(t, rs, "db-rdb"); !strings.Contains(r.NotPricedReason, "does not price database plan") {
		t.Errorf("rdb reason: %q", r.NotPricedReason)
	}
	// The reason names what is really missing: an engine CostMap has a rule for is never blamed.
	const seeBilled = " The billed amount shows the real charge."
	for id, want := range map[string]string{
		"db-other":    `CostMap has no price rule for database engine "kafka".` + seeBilled,
		"db-noplan":   "The database has no plan in the API answer." + seeBilled,
		"db-noengine": "The database has no engine type in the API answer." + seeBilled,
		"db-nothing":  "The database has no plan in the API answer." + seeBilled,
	} {
		if r := find(t, rs, id); r.NotPricedReason != want || len(r.Lines) != 0 {
			t.Errorf("%s: reason %q, %d lines", id, r.NotPricedReason, len(r.Lines))
		}
	}
	if l := lineOf(t, find(t, rs, "db-pg"), "Additional disk space"); l.Basis != model.BasisNone || l.Quantity != 100 {
		t.Errorf("database extra disk: %+v", l)
	}
	if l := lineOf(t, find(t, rs, "b-simple"), "Backup storage"); !l.UpperBound || !strings.Contains(l.Note, "Simple Backup") {
		t.Errorf("simple backup storage: %+v", l)
	}
	if l := lineOf(t, find(t, rs, "b-ondemand"), "Backup storage"); l.UpperBound {
		t.Errorf("on-demand backup must not be an upper bound: %+v", l)
	}
	for _, id := range []string{"g-2", "k-dev"} { // price 0 in the list
		if l := find(t, rs, id).Lines[0]; l.Basis != model.BasisFree {
			t.Errorf("%s: %+v", id, l)
		}
	}
	for id, basis := range map[string]model.Basis{
		"ip/2001:db8::1": model.BasisFree, "ip/192.0.2.5": model.BasisFree, "n-1": model.BasisFree, "r-1": model.BasisFree,
		"ip/203.0.113.20": model.BasisIncluded, "d-plan": model.BasisIncluded,
	} {
		if l := find(t, rs, id).Lines[0]; l.Basis != basis {
			t.Errorf("%s: basis %s, want %s", id, l.Basis, basis)
		}
	}

	// Included items name their server; attachments use resource ids.
	if l := find(t, rs, "d-plan").Lines[0]; !strings.Contains(l.Note, `server "backup"`) {
		t.Errorf("included storage note: %q", l.Note)
	}
	if l := find(t, rs, "ip/203.0.113.20").Lines[0]; !strings.Contains(l.Note, `server "fixed"`) {
		t.Errorf("included address note: %q", l.Note)
	}
	for id, parent := range map[string]string{
		"d-extra": "s-backup", "d-plan": "s-backup", "ip/203.0.113.21": "s-cn", "b-ondemand": "d-standard",
		"node-group/k-prod/gp": "k-prod",
	} {
		if r := find(t, rs, id); len(r.AttachedTo) != 1 || r.AttachedTo[0] != parent {
			t.Errorf("%s: AttachedTo = %v, want [%s]", id, r.AttachedTo, parent)
		}
	}
	if r := find(t, rs, "ip/203.0.113.22"); r.State != "detached" || len(r.AttachedTo) != 0 {
		t.Errorf("floating address: %+v", r)
	}
	if got := find(t, rs, "s-fixed").Addresses; len(got) != 3 || got[0] != "203.0.113.20" {
		t.Errorf("server addresses: %v", got)
	}
}

func TestNoPriceList(t *testing.T) {
	inv := &inventory{
		servers:  []server{{UUID: "s", Zone: "fi-hel1", Plan: "1xCPU-1GB", State: "started"}},
		storages: []storage{{UUID: "d", Type: "normal", Tier: "maxiops", Size: n(10), Zone: "fi-hel1", PartOfPlan: true}},
		networks: []network{{UUID: "n", Type: "private"}},
	}
	rs, _ := build(inv, newPricer(nil, "EUR"), nil)
	if r := find(t, rs, "s"); r.NotPricedReason != "The UpCloud price list could not be read." || len(r.Lines) != 0 {
		t.Errorf("server without price list: %+v", r)
	}
	if r := find(t, rs, "d"); len(r.Lines) != 1 || r.Lines[0].Basis != model.BasisIncluded || r.Lines[0].Currency != "EUR" {
		t.Errorf("included storage without price list: %+v", r)
	}
	if r := find(t, rs, "n"); len(r.Lines) != 1 || r.Lines[0].Basis != model.BasisFree {
		t.Errorf("network without price list: %+v", r)
	}
}

func TestDuplicateIDsAreDropped(t *testing.T) {
	inv := &inventory{clusters: []cluster{{UUID: "k", Plan: "dev-md", Zone: "fi-hel1"}, {UUID: "k", Plan: "prod-md-ha", Zone: "fi-hel1"}, {Plan: "dev-md"}}}
	rs, dropped := build(inv, newPricer(testBook(t), ""), nil)
	if len(rs) != 1 || dropped != 2 || rs[0].Type != "dev-md" {
		t.Errorf("resources %d, dropped %d", len(rs), dropped)
	}
}

func TestPlanFamily(t *testing.T) {
	plans := map[string]plan{"1xCPU-1GB": {Name: "1xCPU-1GB", Family: "general_purpose"}}
	for name, want := range map[string]string{
		"custom": "custom", "1xCPU-1GB": "general_purpose", "STARTER-1xCPU-1GB": "starter", "PREMIUM-2xCPU-4GB": "premium",
		"CLOUDNATIVE-1xCPU-4GB": "cloud_native", "GPU-SPOT-8xCPU-64GB-1xL4": "gpu", "DEV-1xCPU-1GB": "developer",
		"HICPU-8xCPU-12GB": "general_purpose", "HIMEM-2xCPU-8GB": "general_purpose", "2xCPU-4GB": "",
	} {
		if got := planFamily(name, plans); got != want {
			t.Errorf("planFamily(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestBackupType(t *testing.T) {
	for in, want := range map[string]string{
		"no": "", "": "", "0100,dailies": "dailies", "2230,daily": "daily", "0430,weeklies": "weeklies",
		"0430,monthlies": "monthlies", "0430,yearly": "", "0430": "",
	} {
		if got := backupType(in); got != want {
			t.Errorf("backupType(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNum(t *testing.T) {
	for v, want := range map[float64]string{1: "1", 672: "672", 0.012053: "0.012053", 0.0034: "0.0034", 2.5: "2.5", 0: "0"} {
		if got := num(v); got != want {
			t.Errorf("num(%v) = %q, want %q", v, got, want)
		}
	}
}

// Simple Backup of a flexible server is priced on its storage devices. The line on the server says so with a known
// zero; a line with basis "none" would make the view call the server partly not priced although nothing is missing.
func TestFlexibleServerBackupIsCountedOnItsDevices(t *testing.T) {
	const de = "de-fra1"
	inv := &inventory{
		servers: []server{
			{UUID: "s-flex", Title: "flex", Zone: de, State: "started", Plan: "custom", CoreNumber: n(2), MemoryAmount: n(4096),
				SimpleBackup: "0100,dailies",
				StorageDevices: struct {
					Device []storageDevice `json:"storage_device"`
				}{[]storageDevice{{Storage: "d-flex"}}}},
		},
		storages: []storage{{UUID: "d-flex", Type: "normal", Tier: "maxiops", Size: n(50), Zone: de}},
	}
	rs, dropped := build(inv, newPricer(testBook(t), ""), nil)
	if dropped != 0 {
		t.Fatalf("dropped = %d", dropped)
	}
	srv := find(t, rs, "s-flex")
	if srv.NotPricedReason != "" {
		t.Fatalf("server not priced: %s", srv.NotPricedReason)
	}
	for _, l := range srv.Lines {
		if l.Basis == model.BasisNone {
			t.Errorf("line %q has basis none: the server would read partly not priced", l.Component)
		}
	}
	l := lineOf(t, srv, "Simple Backup (dailies)")
	if l.Basis != model.BasisIncluded || l.Amount != 0 || l.Formula == "" || l.Source == "" || l.Currency != "EUR" ||
		!strings.Contains(l.Note, "on the storage devices of this server") {
		t.Errorf("server backup line: %+v", l)
	}
	// The amount is on the device: 50 x 0.0069 / 100 x 720 = 2.484.
	if bl := lineOf(t, find(t, rs, "d-flex"), "Simple Backup (dailies) of this device"); bl.Basis != model.BasisList || bl.Amount != 2_484_000 {
		t.Errorf("device backup line: %+v", bl)
	}
}
