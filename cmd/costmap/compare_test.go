package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/moveinfra/costmap/internal/eucompare"
)

// demoTestApp is a test app with the three made-up accounts of "costmap demo" stored.
func demoTestApp(t *testing.T) *app {
	t.Helper()
	a, _ := testApp(t)
	if err := a.seedDemo(); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestCompareCommand(t *testing.T) {
	a := demoTestApp(t)
	code, out, errText := runCmd(func(args []string, o, e *bytes.Buffer) int { return a.cmdCompare(args, o, e) })
	if code != exitOK {
		t.Fatalf("compare: exit %d, %s", code, errText)
	}
	if p := os.Getenv("COMPARE_OUT"); p != "" {
		_ = os.WriteFile(p, []byte(out), 0o644)
	}
	snap := eucompare.Snapshot()
	for _, want := range []string{
		"AWS, the compared part", "UpCloud", "Hetzner", "Scaleway", "OVHcloud",
		"Compared: ", " of the AWS run rate of at least ",
		"Not compared:", "NAT gateway: no direct equivalent in the index",
		"Demo UpCloud is already on an EU-owned cloud (UpCloud): not compared.",
		"prices of " + snap.Generated, "CC BY 4.0",
		eucompare.CallText + ": " + eucompare.CallURL + "\n" + eucompare.CallOffer,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("compare output lacks %q:\n%s", want, out)
		}
	}
	if strings.Count(out, eucompare.CallURL) != 1 {
		t.Errorf("the address of the call is printed %d times, want once", strings.Count(out, eucompare.CallURL))
	}

	code, out, errText = runCmd(func(args []string, o, e *bytes.Buffer) int { return a.cmdCompare(args, o, e) }, "--format", "json", "--currency", "usd")
	if code != exitOK {
		t.Fatalf("compare json: exit %d, %s", code, errText)
	}
	var c eucompare.Comparison
	if err := json.Unmarshal([]byte(out), &c); err != nil {
		t.Fatal(err)
	}
	if c.Currency != "USD" || c.Compared == 0 || c.Compared > c.Resources || c.Index.Date != snap.Generated || len(c.Providers) != 4 {
		t.Errorf("compare json: currency %s, %d of %d compared, index %q, %d providers", c.Currency, c.Compared, c.Resources, c.Index.Date, len(c.Providers))
	}

	code, out, errText = runCmd(func(args []string, o, e *bytes.Buffer) int { return a.cmdCompare(args, o, e) }, "--format", "csv")
	if code != exitOK {
		t.Fatalf("compare csv: exit %d, %s", code, errText)
	}
	recs, err := csv.NewReader(strings.NewReader(out)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) < 2 || recs[0][0] != "account" || len(recs[1]) != len(recs[0]) {
		t.Fatalf("compare csv: %d records, header %v", len(recs), recs[0])
	}
	if len(recs)-1 != len(c.Rows) {
		t.Errorf("compare csv has %d rows, the comparison %d", len(recs)-1, len(c.Rows))
	}
}

func TestCompareRefusesBadFlags(t *testing.T) {
	a := demoTestApp(t)
	for _, args := range [][]string{{"--format", "xml"}, {"--currency", "GBP"}, {"extra"}} {
		code, _, _ := runCmd(func(args []string, o, e *bytes.Buffer) int { return a.cmdCompare(args, o, e) }, args...)
		if code != exitUsage {
			t.Errorf("compare %v: exit %d, want %d", args, code, exitUsage)
		}
	}
	b, _ := testApp(t)
	if code, _, _ := runCmd(func(args []string, o, e *bytes.Buffer) int { return b.cmdCompare(args, o, e) }); code != exitFail {
		t.Errorf("compare without a scan: exit %d, want %d", code, exitFail)
	}
}

func TestUsageNamesCompare(t *testing.T) {
	if !strings.Contains(usage, "costmap compare [--currency EUR|USD|native] [--format text|json|csv]") {
		t.Error("the help text does not name costmap compare")
	}
}
