package billed

import "testing"

func TestValidTable(t *testing.T) {
	for _, ok := range []string{
		"example-billing-123456.billing_export.gcp_billing_export_v1_0123AB_4567CD_89EF01",
		"example.com:example-project.ds.t1",
	} {
		if !ValidTable(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{
		"", "dataset.table", "p.d.t", "example-project.ds", "example-project.ds.t`; DROP TABLE x; --",
		"example-project.ds.t x", "Example-Project.ds.t", "example-project.ds.t.u",
	} {
		if ValidTable(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
	p, d, tb, ok := SplitTable("example.com:example-project.ds.t1")
	if !ok || p != "example.com:example-project" || d != "ds" || tb != "t1" {
		t.Errorf("%q %q %q %v", p, d, tb, ok)
	}
}
