package gcp

import (
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
)

func atoi(s string) (int, error) { return strconv.Atoi(s) }

// ---- Cloud SQL ----

type sqlInstance struct {
	Name               string `json:"name"`
	DatabaseVersion    string `json:"databaseVersion"`
	Region             string `json:"region"`
	GceZone            string `json:"gceZone"`
	State              string `json:"state"`
	InstanceType       string `json:"instanceType"`
	MasterInstanceName string `json:"masterInstanceName"`
	CreateTime         string `json:"createTime"`
	SelfLink           string `json:"selfLink"`
	Settings           struct {
		Tier             string            `json:"tier"`
		DataDiskSizeGb   i64               `json:"dataDiskSizeGb"`
		DataDiskType     string            `json:"dataDiskType"`
		AvailabilityType string            `json:"availabilityType"`
		Edition          string            `json:"edition"`
		ActivationPolicy string            `json:"activationPolicy"`
		UserLabels       map[string]string `json:"userLabels"`
	} `json:"settings"`
	IPAddresses []struct {
		Type      string `json:"type"`
		IPAddress string `json:"ipAddress"`
	} `json:"ipAddresses"`
}

func (r *run) readSQL() (int, error) {
	var all []sqlInstance
	err := r.c.pages(r.ctx, call{api: apiSQL, perm: "cloudsql.instances.list", path: r.projectPath() + "/instances", query: url.Values{"maxResults": {"500"}}},
		func(raw json.RawMessage) (string, error) { return listed(raw, &all) })
	if err != nil {
		return 0, err
	}
	for _, s := range all {
		if r.inScope(s.Region) {
			r.sql = append(r.sql, s)
		}
	}
	return len(r.sql), nil
}

// ---- Cloud Storage ----

type bucket struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Location     string            `json:"location"`
	LocationType string            `json:"locationType"`
	StorageClass string            `json:"storageClass"`
	TimeCreated  string            `json:"timeCreated"`
	Labels       map[string]string `json:"labels"`
	Autoclass    struct {
		Enabled bool `json:"enabled"`
	} `json:"autoclass"`
}

func (r *run) readBuckets() (int, error) {
	var all []bucket
	err := r.c.pages(r.ctx, call{api: apiStorage, perm: "storage.buckets.list", path: "/b",
		query: url.Values{"project": {r.project}, "projection": {"noAcl"}, "maxResults": {"1000"}}},
		func(raw json.RawMessage) (string, error) { return listed(raw, &all) })
	if err != nil {
		return 0, err
	}
	for _, b := range all {
		if r.inScope(strings.ToLower(b.Location)) {
			r.buckets = append(r.buckets, b)
		}
	}
	return len(r.buckets), nil
}

// ---- GKE ----

type cluster struct {
	Name             string            `json:"name"`
	Location         string            `json:"location"`
	Status           string            `json:"status"`
	CurrentNodeCount int               `json:"currentNodeCount"`
	CreateTime       string            `json:"createTime"`
	CurrentMaster    string            `json:"currentMasterVersion"`
	SelfLink         string            `json:"selfLink"`
	ResourceLabels   map[string]string `json:"resourceLabels"`
	Autopilot        struct {
		Enabled bool `json:"enabled"`
	} `json:"autopilot"`
	NodePools []struct {
		Name   string `json:"name"`
		Config struct {
			MachineType string `json:"machineType"`
		} `json:"config"`
	} `json:"nodePools"`
}

func (r *run) readClusters() (int, error) {
	var page struct {
		Clusters     []cluster `json:"clusters"`
		MissingZones []string  `json:"missingZones"`
	}
	if err := r.c.get(r.ctx, call{api: apiContainer, perm: "container.clusters.list", path: r.projectPath() + "/locations/-/clusters"}, &page); err != nil {
		return 0, err
	}
	for _, c := range page.Clusters {
		if r.inScope(c.Location) {
			r.clusters = append(r.clusters, c)
		}
	}
	if len(page.MissingZones) > 0 {
		r.scan.Gaps = append(r.scan.Gaps, partialGap("gke clusters", "Kubernetes Engine did not answer for the zones "+strings.Join(page.MissingZones, ", ")+"."))
	}
	return len(r.clusters), nil
}
