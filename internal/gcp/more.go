package gcp

import (
	"encoding/json"
	"net/url"
	"strings"
)

// ---- Cloud NAT (Cloud Routers with a NAT configuration) ----

type router struct {
	Name              string `json:"name"`
	Region            string `json:"region"`
	Network           string `json:"network"`
	CreationTimestamp string `json:"creationTimestamp"`
	SelfLink          string `json:"selfLink"`
	Nats              []struct {
		Name                          string   `json:"name"`
		NatIPAllocateOption           string   `json:"natIpAllocateOption"`
		NatIps                        []string `json:"natIps"`
		SourceSubnetworkIPRangesToNat string   `json:"sourceSubnetworkIpRangesToNat"`
		Subnetworks                   []struct {
			Name string `json:"name"`
		} `json:"subnetworks"`
	} `json:"nats"`
}

// readRouters lists the Cloud Routers; only the NAT gateways on them become resources (a router alone is free).
func (r *run) readRouters() (int, error) {
	var all []router
	err := r.c.pages(r.ctx, call{api: apiCompute, perm: "compute.routers.list", path: r.projectPath() + "/aggregated/routers", query: listQuery()},
		func(raw json.RawMessage) (string, error) { return aggregated(raw, "routers", &all) })
	if err != nil {
		return 0, err
	}
	n := 0
	for _, rt := range all {
		if r.inScope(lastPart(rt.Region)) && len(rt.Nats) > 0 {
			r.routers = append(r.routers, rt)
			n += len(rt.Nats)
		}
	}
	return n, nil
}

// ---- Backup for GKE ----

type backupPlan struct {
	Name              string `json:"name"` // projects/p/locations/l/backupPlans/b
	Cluster           string `json:"cluster"`
	State             string `json:"state"`
	ProtectedPodCount int    `json:"protectedPodCount"`
	CreateTime        string `json:"createTime"`
	Deactivated       bool   `json:"deactivated"`
	BackupSchedule    struct {
		CronSchedule string `json:"cronSchedule"`
		Paused       bool   `json:"paused"`
	} `json:"backupSchedule"`
	RetentionPolicy struct {
		BackupRetainDays int `json:"backupRetainDays"`
	} `json:"retentionPolicy"`
	Labels map[string]string `json:"labels"`

	// Read with backups.list: the stored bytes of the kept backups, and whether that read worked.
	backupBytes float64
	backups     int
	sizesErr    error
}

type gkeBackup struct {
	Name      string `json:"name"`
	State     string `json:"state"`
	SizeBytes i64    `json:"sizeBytes"`
}

func (r *run) readBackupPlans() (int, error) {
	var all []backupPlan
	err := r.c.pages(r.ctx, call{api: apiGKEBackup, perm: "gkebackup.backupPlans.list", path: r.projectPath() + "/locations/-/backupPlans"},
		func(raw json.RawMessage) (string, error) {
			var page struct {
				BackupPlans   []backupPlan `json:"backupPlans"`
				NextPageToken string       `json:"nextPageToken"`
			}
			if err := json.Unmarshal(raw, &page); err != nil {
				return "", err
			}
			all = append(all, page.BackupPlans...)
			return page.NextPageToken, nil
		})
	if err != nil {
		return 0, err
	}
	for i := range all {
		p := &all[i]
		if !r.inScope(planLocation(p.Name)) {
			continue
		}
		// The sizes of the backups the plan keeps, for the storage line.
		err := r.c.pages(r.ctx, call{api: apiGKEBackup, perm: "gkebackup.backups.list", path: "/" + escapePath(p.Name) + "/backups"},
			func(raw json.RawMessage) (string, error) {
				var page struct {
					Backups       []gkeBackup `json:"backups"`
					NextPageToken string      `json:"nextPageToken"`
				}
				if err := json.Unmarshal(raw, &page); err != nil {
					return "", err
				}
				for _, b := range page.Backups {
					if b.State == "SUCCEEDED" {
						p.backupBytes += float64(b.SizeBytes)
						p.backups++
					}
				}
				return page.NextPageToken, nil
			})
		if err != nil {
			if r.ctx.Err() != nil {
				return 0, r.ctx.Err()
			}
			p.sizesErr = err
		}
		r.plans = append(r.plans, *p)
	}
	return len(r.plans), nil
}

// planLocation returns the location of a resource name ".../locations/<l>/...".
func planLocation(name string) string {
	parts := strings.Split(name, "/")
	for i := 0; i+1 < len(parts); i++ {
		if parts[i] == "locations" {
			return parts[i+1]
		}
	}
	return ""
}

// escapePath escapes each segment of a resource name.
func escapePath(name string) string {
	parts := strings.Split(name, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// ---- Cloud Run ----

type runService struct {
	Name       string            `json:"name"` // projects/p/locations/l/services/s
	UID        string            `json:"uid"`
	URI        string            `json:"uri"`
	CreateTime string            `json:"createTime"`
	Ingress    string            `json:"ingress"`
	Labels     map[string]string `json:"labels"`
	Scaling    struct {
		MinInstanceCount int `json:"minInstanceCount"`
	} `json:"scaling"`
	Template struct {
		Scaling struct {
			MinInstanceCount int `json:"minInstanceCount"`
			MaxInstanceCount int `json:"maxInstanceCount"`
		} `json:"scaling"`
		Containers []struct {
			Resources struct {
				Limits  map[string]string `json:"limits"`
				CPUIdle *bool             `json:"cpuIdle"`
			} `json:"resources"`
		} `json:"containers"`
	} `json:"template"`
}

func (r *run) readRunServices() (int, error) {
	var all []runService
	err := r.c.pages(r.ctx, call{api: apiRun, perm: "run.services.list", path: r.projectPath() + "/locations/-/services"},
		func(raw json.RawMessage) (string, error) {
			var page struct {
				Services      []runService `json:"services"`
				NextPageToken string       `json:"nextPageToken"`
			}
			if err := json.Unmarshal(raw, &page); err != nil {
				return "", err
			}
			all = append(all, page.Services...)
			return page.NextPageToken, nil
		})
	if err != nil {
		return 0, err
	}
	for _, s := range all {
		if r.inScope(planLocation(s.Name)) {
			r.runs = append(r.runs, s)
		}
	}
	return len(r.runs), nil
}
