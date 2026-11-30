package findings

import (
	"strings"
	"testing"

	"github.com/moveinfra/costmap/internal/model"
)

const gceID = "//compute.googleapis.com/projects/example-project-123456/zones/europe-west1-b/instances/web-1"

func gceInstance() model.Resource {
	return model.Resource{
		ID: gceID, Provider: "gcp", Kind: kindGCEInstance, Name: "web-1", State: "running", Type: "n2-standard-4",
		Created: ago(200), Lines: []model.CostLine{listLine(100), listLine(55)},
		Attrs: map[string]string{"vcpu": "4", "memory_gib": "16", "smaller_type": "n2-standard-2", "smaller_monthly": "77.99"},
		Usage: &model.Usage{Days: 30, CPUMax: fp(35), CPUP99: fp(35), CPUAvg: fp(15)},
	}
}

func findOne(t *testing.T, r model.Resource, extra ...model.Resource) []model.Finding {
	t.Helper()
	scan := &model.Scan{Provider: "gcp", Currency: "USD", Resources: append([]model.Resource{r}, extra...)}
	Annotate(scan, testNow)
	return scan.Resources[0].Findings
}

func codesOf(fs []model.Finding) string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Code)
	}
	return strings.Join(out, ",")
}

func TestGCPFindings(t *testing.T) {
	disk := model.Resource{ID: "d", Provider: "gcp", Kind: kindGCEDisk, Type: "pd-ssd", State: "unattached", Created: ago(100),
		Attrs: map[string]string{"size_gb": "200"}, Lines: []model.CostLine{monthLine(37.4)}}
	ip := model.Resource{ID: "a", Provider: "gcp", Kind: kindGCEAddress, State: "reserved", Lines: []model.CostLine{listLine(7.3)}}
	snap := model.Resource{ID: "s", Provider: "gcp", Kind: kindGCESnapshot, State: "ready", Created: ago(300), Lines: []model.CostLine{monthLine(0.15)}}
	cases := []struct {
		name   string
		r      model.Resource
		code   string
		saving model.Micros
		kind   model.SavingKind
	}{
		{"oversized", gceInstance(), codeGCEOversized, model.FromFloat(155 - 77.99), model.SavingEstimate},
		{"idle", with(gceInstance(), func(r *model.Resource) { r.Usage.CPUMax, r.Usage.CPUP99 = fp(3), fp(3) }), codeGCEIdle, model.FromFloat(155), model.SavingExact},
		{"busy", with(gceInstance(), func(r *model.Resource) { r.Usage.CPUMax, r.Usage.CPUP99 = fp(90), fp(80) }), "", 0, ""},
		{"too new", with(gceInstance(), func(r *model.Resource) { r.Created = ago(5) }), "", 0, ""},
		{"short window", with(gceInstance(), func(r *model.Resource) { r.Usage.Days = 6 }), "", 0, ""},
		{"stopped", with(gceInstance(), func(r *model.Resource) { r.State = "terminated" }), "", 0, ""},
		{"shared core not oversized", with(gceInstance(), func(r *model.Resource) { r.Type, r.Attrs["shared_core"] = "e2-medium", "true" }), "", 0, ""},
		{"small not oversized", with(gceInstance(), func(r *model.Resource) { r.Attrs["vcpu"] = "2" }), "", 0, ""},
		{"unattached disk", disk, codePDUnattached, model.FromFloat(37.4), model.SavingExact},
		{"attached disk", with(disk, func(r *model.Resource) { r.State, r.AttachedTo = "in-use", []string{gceID} }), "", 0, ""},
		{"unused ip", ip, codeGCPIPUnused, model.FromFloat(7.3), model.SavingExact},
		{"ip in use", with(ip, func(r *model.Resource) { r.State = "in_use" }), "", 0, ""},
		{"old snapshot", snap, codeGCPSnapshotOld, model.FromFloat(0.15), model.SavingUpper},
		{"new snapshot", with(snap, func(r *model.Resource) { r.Created = ago(30) }), "", 0, ""},
	}
	for _, c := range cases {
		fs := findOne(t, c.r)
		if c.code == "" {
			if len(fs) != 0 {
				t.Errorf("%s: unexpected %s", c.name, codesOf(fs))
			}
			continue
		}
		if len(fs) != 1 || fs[0].Code != c.code || fs[0].Saving != c.saving || fs[0].SavingKind != c.kind || fs[0].Title == "" || fs[0].Evidence == "" {
			t.Errorf("%s: %+v", c.name, fs)
		}
	}
	// An AWS kind is never judged by a GCP rule, and the other way round.
	aws := with(gceInstance(), func(r *model.Resource) { r.Kind, r.Provider = "aws.ec2.instance", "aws" })
	for _, f := range findOne(t, aws) {
		if strings.HasPrefix(f.Code, "gce.") {
			t.Errorf("aws instance got %s", f.Code)
		}
	}
}

func TestGCPCheckedFor(t *testing.T) {
	noUsage := with(gceInstance(), func(r *model.Resource) { r.Usage = nil })
	scan := &model.Scan{Provider: "gcp", Finished: testNow, Resources: []model.Resource{gceInstance(), noUsage}}
	checked, notChecked := CheckedFor([]*model.Scan{scan})
	all := strings.Join(checked, "\n") + "\n" + strings.Join(notChecked, "\n")
	for _, want := range []string{
		"Google Cloud: running Compute Engine instances with a CPU peak under 5% for at least 13 days (checked for 1 of 2 running Compute Engine instances)",
		"Google Cloud: persistent disks not attached to any instance (none in the scan)",
		"not checked for 1 of 2 running Compute Engine instances, the scan has no measured usage for them",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in\n%s", want, all)
		}
	}
	if strings.Contains(all, "AWS:") || strings.Contains(all, "UpCloud:") {
		t.Errorf("rules of other providers listed:\n%s", all)
	}
	// AWS scans do not list the GCP rules.
	checked, _ = CheckedFor([]*model.Scan{{Provider: "aws", Resources: []model.Resource{{Kind: "aws.ec2.instance"}}}})
	if strings.Contains(strings.Join(checked, "\n"), "Google Cloud") {
		t.Error("GCP rules shown for an AWS scan")
	}
}
