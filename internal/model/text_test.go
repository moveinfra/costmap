package model

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

func TestSymbol(t *testing.T) {
	for cur, want := range map[string]string{"USD": "$", "usd": "$", "EUR": "€", " eur ": "€", "GBP": "GBP ", "sek": "SEK ", "": ""} {
		if got := Symbol(cur); got != want {
			t.Errorf("Symbol(%q) = %q, want %q", cur, got, want)
		}
	}
}

func TestAmount(t *testing.T) {
	tests := []struct {
		m    Micros
		cur  string
		want string
	}{
		{0, "USD", "$0.00"},
		{1, "USD", "<$0.01"},
		{4_999, "EUR", "<€0.01"},
		{5_000, "EUR", "€0.01"},
		{162_670_000, "EUR", "€162.67"},
		{1_052_000_000, "EUR", "€1,052.00"},
		{1_234_567_891_234, "USD", "$1,234,567.89"},
		{9_520_000, "GBP", "GBP 9.52"},
		{9_520_000, "", "9.52"},
		{-9_520_000, "USD", "-$9.52"},
		{-1, "EUR", "-<€0.01"},
	}
	for _, tc := range tests {
		if got := Amount(tc.m, tc.cur); got != tc.want {
			t.Errorf("Amount(%d, %q) = %q, want %q", tc.m, tc.cur, got, tc.want)
		}
	}
}

// A unit that counts things follows its quantity; a unit of measure never changes.
func TestUnitFor(t *testing.T) {
	tests := []struct {
		q    float64
		unit string
		want string
	}{
		{1, "instance", "instance"},
		{2, "instance", "instances"},
		{0, "instance", "instances"},
		{1.5, "node", "nodes"},
		{2, "Availability Zone", "Availability Zones"},
		{1, "Availability Zone", "Availability Zone"},
		{3, "server", "servers"},
		{2, "gateway", "gateways"},
		{4, "key", "keys"},
		{2, "key-month", "key-months"},
		{1, "key-month", "key-month"},
		{5, "secret", "secrets"},
		{2, "secret-month", "secret-months"},
		{26, "zone", "zones"},
		{3, "cluster", "clusters"},
		{2, "address", "addresses"},
		{2, "load balancer", "load balancers"},
		{2, "service", "services"},
		{2, "network", "networks"},
		{2, "router", "routers"},
		// A collector that names its unit in the plural gets the singular for one.
		{1, "cores", "core"},
		{4, "cores", "cores"},
		{1, "nodes", "node"},
		{3, "nodes", "nodes"},
		{1, "steps of 250 GiB", "step of 250 GiB"},
		{2, "steps of 250 GiB", "steps of 250 GiB"},
		// Units of measure.
		{2, "GB", "GB"},
		{200, "GB-month", "GB-month"},
		{1, "GB-month", "GB-month"},
		{3000, "IOPS-month", "IOPS-month"},
		{125, "MiB/s-month", "MiB/s-month"},
		{25, "GiB", "GiB"},
		{4096, "MB", "MB"},
		{0.25, "vCPU", "vCPU"},
		{5, "RCU", "RCU"},
		{2, "x 250 GiB", "x 250 GiB"},
		{2, "", ""},
		{2, "something new", "something new"},
	}
	for _, tc := range tests {
		if got := UnitFor(tc.q, tc.unit); got != tc.want {
			t.Errorf("UnitFor(%v, %q) = %q, want %q", tc.q, tc.unit, got, tc.want)
		}
	}
	// No word is the singular of one unit and the plural of another: the two tables cannot disagree.
	for one, many := range countUnits {
		if _, clash := countUnits[many]; clash || one == many {
			t.Errorf("count unit %q: its plural %q is listed as a singular too", one, many)
		}
	}
}

// measureUnits are the units of the collectors that measure something: they read the same for every quantity.
var measureUnits = map[string]bool{
	"GB": true, "GB-month": true, "GiB": true, "IOPS-month": true, "MiB/s-month": true, "MB": true,
	"vCPU": true, "RCU": true, "WCU": true, "x 250 GiB": true,
}

// unitArg says which argument of a function that builds a cost line is the unit.
var unitArg = map[string]int{
	"HourlyLine": 2, "MonthlyLine": 2, "UsageLine": 2, "sharedUsageLines": 1, "capacity": 1,
	"line": 2, "free": 2, "included": 2, "unpriced": 2,
	"awsHourly": 2, "awsMonthly": 2, "awsUsage": 2, "upLine": 2, "upFree": 2, "upIncluded": 2,
}

// Every unit a collector or the demo data gives a cost line is known here as a unit that counts things (and has a
// plural in countUnits) or as a unit of measure. A new unit fails this test until it is put in one of the two, so
// that "2 Availability Zone" cannot come back with the next collector.
func TestEveryUnitOfTheCollectorsIsClassified(t *testing.T) {
	units := map[string][]string{}
	fset := token.NewFileSet()
	for _, dir := range []string{"../aws/collect", "../upcloud", "../fake"} {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			lit := func(e ast.Expr) (string, bool) {
				b, ok := e.(*ast.BasicLit)
				if !ok || b.Kind != token.STRING {
					return "", false
				}
				s, err := strconv.Unquote(b.Value)
				return s, err == nil
			}
			ast.Inspect(file, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.CallExpr:
					name := ""
					switch f := x.Fun.(type) {
					case *ast.Ident:
						name = f.Name
					case *ast.SelectorExpr:
						name = f.Sel.Name
					}
					if i, ok := unitArg[name]; ok && len(x.Args) > i {
						if u, ok := lit(x.Args[i]); ok {
							units[u] = append(units[u], fset.Position(x.Pos()).String())
						}
					}
				case *ast.CompositeLit:
					// A cost line written out in full: model.CostLine{..., Unit: "zone", ...}.
					if sel, ok := x.Type.(*ast.SelectorExpr); !ok || sel.Sel.Name != "CostLine" {
						break
					}
					for _, e := range x.Elts {
						kv, ok := e.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Unit" {
							if u, ok := lit(kv.Value); ok {
								units[u] = append(units[u], fset.Position(kv.Pos()).String())
							}
						}
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatalf("%s: %v", dir, err)
		}
	}
	var names []string
	for u := range units {
		names = append(names, u)
	}
	sort.Strings(names)
	counted := 0
	for _, u := range names {
		_, one := countUnits[u]
		_, many := countSingular[u]
		switch {
		case u == "":
		case one || many:
			counted++
			if measureUnits[u] {
				t.Errorf("unit %q is listed as a count unit and as a unit of measure", u)
			}
		case !measureUnits[u]:
			t.Errorf("unit %q (%s) is neither a count unit with a plural in countUnits nor a known unit of measure", u, units[u][0])
		}
	}
	// The scan found the sources: the units the task names are among them.
	for _, want := range []string{"instance", "server", "gateway", "Availability Zone", "key-month", "secret-month", "zone", "cluster", "node", "address", "GB-month", "GiB"} {
		if len(units[want]) == 0 {
			t.Errorf("no cost line with the unit %q was found in the sources (found: %s)", want, strings.Join(names, ", "))
		}
	}
	if counted < 10 {
		t.Errorf("only %d count units found in the sources: %s", counted, strings.Join(names, ", "))
	}
}
