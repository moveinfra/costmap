package gcp

import (
	"context"
	"strings"
	"testing"

	"github.com/moveinfra/costmap/internal/provider"
)

func TestCheckUserCredentials(t *testing.T) {
	f := newFakeGoogle(t)
	p, _ := testProvider(t, f, true)
	id, err := p.Check(context.Background(), testAcct)
	if err != nil {
		t.Fatal(err)
	}
	if id.CloudID != testProject || id.Principal != "jane@example.com" || id.OrgCheck != provider.OrgMember || id.OrgID != "111122223333" {
		t.Errorf("identity %+v", id)
	}
	if !strings.Contains(id.Detail, "Example Shop") || !strings.Contains(id.Detail, "123456789012") {
		t.Errorf("detail %q", id.Detail)
	}
	joined := strings.Join(id.Warnings, " ")
	// The scanned project is the quota project: nothing to say about it.
	if !strings.Contains(joined, "jane@example.com") || strings.Contains(joined, "quota project") {
		t.Errorf("warnings %v", id.Warnings)
	}
}

func TestCheckServiceAccount(t *testing.T) {
	f := newFakeGoogle(t)
	p, _ := testProvider(t, f, false)
	id, err := p.Check(context.Background(), testAcct)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(id.Principal, ".iam.gserviceaccount.com") || len(id.Warnings) != 0 {
		t.Errorf("identity %+v", id)
	}
}

func TestCheckOrganization(t *testing.T) {
	cases := map[string]struct {
		override map[string]string
		check    string
	}{
		"folder denied": {map[string]string{"/crm/v3/folders/": "error_denied_compute.json"}, provider.OrgDenied},
	}
	for name, c := range cases {
		f := newFakeGoogle(t)
		for k, v := range c.override {
			f.override[k] = v
		}
		p, _ := testProvider(t, f, true)
		id, err := p.Check(context.Background(), testAcct)
		if err != nil || id.OrgCheck != c.check || id.OrgID != "" {
			t.Errorf("%s: %+v %v", name, id, err)
		}
	}
	// Parents straight from the project.
	f := newFakeGoogle(t)
	p, _ := testProvider(t, f, true)
	c, _, err := p.client(context.Background(), testAcct)
	if err != nil {
		t.Fatal(err)
	}
	for parent, want := range map[string]string{"": provider.OrgNone, "organizations/42": provider.OrgMember, "folders/999": provider.OrgFailed, "weird/1": provider.OrgFailed} {
		if got, _ := organization(context.Background(), c, parent); got != want {
			t.Errorf("%q: %s, want %s", parent, got, want)
		}
	}
}

func TestCheckRefused(t *testing.T) {
	f := newFakeGoogle(t)
	f.override["/crm/"] = "error_denied_compute.json"
	p, _ := testProvider(t, f, true)
	_, err := p.Check(context.Background(), testAcct)
	if err == nil || !strings.Contains(err.Error(), "may not call resourcemanager.projects.get on project "+testProject) {
		t.Errorf("err %v", err)
	}
}

// TestCheckWithoutResourceManager falls back to Compute Engine and says which API to enable.
func TestCheckWithoutResourceManager(t *testing.T) {
	f := newFakeGoogle(t)
	f.override["/crm/"] = "error_disabled_crm.json"
	f.routes["/compute/v1/projects/"+testProject] = "compute_project.json"
	p, _ := testProvider(t, f, true)
	id, err := p.Check(context.Background(), testAcct)
	if err != nil {
		t.Fatal(err)
	}
	if id.OrgCheck != provider.OrgFailed || !strings.Contains(strings.Join(id.Warnings, " "), "Enable the Cloud Resource Manager API in project example-project-123456 so that CostMap can read which organization the project belongs to. https://console.cloud.google.com/apis/library/cloudresourcemanager.googleapis.com?project=example-project-123456") {
		t.Errorf("identity %+v", id)
	}
}
