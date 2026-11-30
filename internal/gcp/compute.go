package gcp

import (
	"encoding/json"
	"net/url"
	"sort"
	"strings"
)

// groupLabels are the only label keys CostMap keeps (label values can hold anything; everything else is dropped at
// the API boundary), the Google spelling of the AWS grouping tags.
var groupLabels = []string{
	"name", "environment", "env", "project", "team", "service", "application", "app", "owner", "cost-center",
	"costcenter", "goog-gke-node", "goog-k8s-cluster-name", "goog-k8s-node-pool-name",
}

func keepLabels(in map[string]string) map[string]string {
	out := map[string]string{}
	for _, k := range groupLabels {
		if v, ok := in[k]; ok && v != "" {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func listQuery() url.Values {
	return url.Values{"maxResults": {"500"}, "returnPartialSuccess": {"true"}}
}

// aggregated decodes one page of an aggregatedList answer: the items of every scope (zone or region) under key.
func aggregated[T any](raw json.RawMessage, key string, out *[]T) (string, error) {
	var page struct {
		Items         map[string]json.RawMessage `json:"items"`
		NextPageToken string                     `json:"nextPageToken"`
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		return "", err
	}
	scopes := make([]string, 0, len(page.Items))
	for s := range page.Items {
		scopes = append(scopes, s)
	}
	sort.Strings(scopes)
	for _, s := range scopes {
		var part map[string]json.RawMessage
		if err := json.Unmarshal(page.Items[s], &part); err != nil {
			return "", err
		}
		if len(part[key]) == 0 {
			continue
		}
		var items []T
		if err := json.Unmarshal(part[key], &items); err != nil {
			return "", err
		}
		*out = append(*out, items...)
	}
	return page.NextPageToken, nil
}

// listed decodes one page of a list answer with "items".
func listed[T any](raw json.RawMessage, out *[]T) (string, error) {
	var page struct {
		Items         []T    `json:"items"`
		NextPageToken string `json:"nextPageToken"`
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		return "", err
	}
	*out = append(*out, page.Items...)
	return page.NextPageToken, nil
}

func (r *run) projectPath() string { return "/projects/" + url.PathEscape(r.project) }

// ---- instances ----

type instance struct {
	ID                string            `json:"id"`
	Name              string            `json:"name"`
	Zone              string            `json:"zone"`
	MachineType       string            `json:"machineType"`
	Status            string            `json:"status"`
	CreationTimestamp string            `json:"creationTimestamp"`
	LastStopTimestamp string            `json:"lastStopTimestamp"`
	CPUPlatform       string            `json:"cpuPlatform"`
	SelfLink          string            `json:"selfLink"`
	Labels            map[string]string `json:"labels"`
	Scheduling        struct {
		ProvisioningModel string `json:"provisioningModel"`
		Preemptible       bool   `json:"preemptible"`
		NodeAffinities    []struct {
			Key string `json:"key"`
		} `json:"nodeAffinities"`
	} `json:"scheduling"`
	Disks []struct {
		Source     string   `json:"source"`
		Boot       bool     `json:"boot"`
		Type       string   `json:"type"`
		DiskSizeGb i64      `json:"diskSizeGb"`
		Licenses   []string `json:"licenses"`
		Interface  string   `json:"interface"`
	} `json:"disks"`
	NetworkInterfaces []struct {
		Network       string `json:"network"`
		Subnetwork    string `json:"subnetwork"`
		NetworkIP     string `json:"networkIP"`
		AccessConfigs []struct {
			NatIP       string `json:"natIP"`
			Type        string `json:"type"`
			NetworkTier string `json:"networkTier"`
		} `json:"accessConfigs"`
	} `json:"networkInterfaces"`
	GuestAccelerators []struct {
		AcceleratorType  string `json:"acceleratorType"`
		AcceleratorCount int    `json:"acceleratorCount"`
	} `json:"guestAccelerators"`
}

func (r *run) readInstances() (int, error) {
	var all []instance
	err := r.c.pages(r.ctx, call{api: apiCompute, perm: "compute.instances.list", path: r.projectPath() + "/aggregated/instances", query: listQuery()},
		func(raw json.RawMessage) (string, error) { return aggregated(raw, "instances", &all) })
	if err != nil {
		return 0, err
	}
	for _, in := range all {
		if r.inScope(lastPart(in.Zone)) {
			r.instances = append(r.instances, in)
		}
	}
	return len(r.instances), nil
}

// machineType is the size of a machine type (Compute Engine machineTypes.get).
type machineType struct {
	Name        string `json:"name"`
	GuestCpus   int    `json:"guestCpus"`
	MemoryMb    int    `json:"memoryMb"`
	IsSharedCPU bool   `json:"isSharedCpu"`
}

// readMachineTypes reads the size of every machine type the instances use, once per zone and type. Custom types are
// read from their name. A type that cannot be read leaves its instances without a size (and without a price).
func (r *run) readMachineTypes() {
	r.types = map[string]machineType{}
	failed := 0
	var firstErr error
	for _, in := range r.instances {
		zone, typ := lastPart(in.Zone), lastPart(in.MachineType)
		key := zone + "/" + typ
		if _, ok := r.types[key]; ok || typ == "" {
			continue
		}
		if mt, ok := customType(typ); ok {
			r.types[key] = mt
			continue
		}
		var mt machineType
		err := r.c.get(r.ctx, call{api: apiCompute, perm: "compute.machineTypes.get",
			path: r.projectPath() + "/zones/" + url.PathEscape(zone) + "/machineTypes/" + url.PathEscape(typ)}, &mt)
		if err != nil {
			if r.ctx.Err() != nil {
				return
			}
			failed++
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		r.types[key] = mt
	}
	if firstErr != nil {
		r.fail("machine types", "compute.machineTypes.get", "no instances", firstErr)
	}
}

// customType reads the size of a custom machine type from its name: "custom-4-16384", "n2-custom-4-16384" or
// "n2-custom-4-16384-ext" (vCPUs, then memory in MB).
func customType(name string) (machineType, bool) {
	parts := strings.Split(name, "-")
	i := -1
	for j, p := range parts {
		if p == "custom" {
			i = j
		}
	}
	if i < 0 || i+2 >= len(parts) {
		return machineType{}, false
	}
	cpu, err1 := atoi(parts[i+1])
	mem, err2 := atoi(parts[i+2])
	if err1 != nil || err2 != nil || cpu <= 0 || mem <= 0 {
		return machineType{}, false
	}
	return machineType{Name: name, GuestCpus: cpu, MemoryMb: mem}, true
}

// ---- disks ----

type disk struct {
	ID                string            `json:"id"`
	Name              string            `json:"name"`
	SizeGb            i64               `json:"sizeGb"`
	Type              string            `json:"type"`
	Zone              string            `json:"zone"`
	Region            string            `json:"region"`
	Users             []string          `json:"users"`
	Status            string            `json:"status"`
	CreationTimestamp string            `json:"creationTimestamp"`
	LastDetach        string            `json:"lastDetachTimestamp"`
	SourceImage       string            `json:"sourceImage"`
	ProvisionedIops   i64               `json:"provisionedIops"`
	SelfLink          string            `json:"selfLink"`
	Labels            map[string]string `json:"labels"`
	ReplicaZones      []string          `json:"replicaZones"`
}

func (r *run) readDisks() (int, error) {
	var all []disk
	err := r.c.pages(r.ctx, call{api: apiCompute, perm: "compute.disks.list", path: r.projectPath() + "/aggregated/disks", query: listQuery()},
		func(raw json.RawMessage) (string, error) { return aggregated(raw, "disks", &all) })
	if err != nil {
		return 0, err
	}
	for _, d := range all {
		loc := lastPart(d.Zone)
		if loc == "" {
			loc = lastPart(d.Region)
		}
		if r.inScope(loc) {
			r.disks = append(r.disks, d)
		}
	}
	return len(r.disks), nil
}

// ---- addresses ----

type address struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	Address           string   `json:"address"`
	Status            string   `json:"status"`
	AddressType       string   `json:"addressType"`
	Users             []string `json:"users"`
	Region            string   `json:"region"`
	CreationTimestamp string   `json:"creationTimestamp"`
	IPVersion         string   `json:"ipVersion"`
	NetworkTier       string   `json:"networkTier"`
	Purpose           string   `json:"purpose"`
	SelfLink          string   `json:"selfLink"`
}

// readAddresses lists the regional and the global static addresses. Internal addresses are free and left out.
func (r *run) readAddresses() (int, error) {
	var all []address
	err := r.c.pages(r.ctx, call{api: apiCompute, perm: "compute.addresses.list", path: r.projectPath() + "/aggregated/addresses", query: listQuery()},
		func(raw json.RawMessage) (string, error) { return aggregated(raw, "addresses", &all) })
	if err != nil {
		return 0, err
	}
	err = r.c.pages(r.ctx, call{api: apiCompute, perm: "compute.globalAddresses.list", path: r.projectPath() + "/global/addresses", query: url.Values{"maxResults": {"500"}}},
		func(raw json.RawMessage) (string, error) { return listed(raw, &all) })
	if err != nil {
		return 0, err
	}
	for _, a := range all {
		if a.AddressType == "INTERNAL" {
			continue
		}
		if r.inScope(lastPart(a.Region)) {
			r.addresses = append(r.addresses, a)
		}
	}
	return len(r.addresses), nil
}

// ---- snapshots ----

type snapshot struct {
	ID                string            `json:"id"`
	Name              string            `json:"name"`
	Status            string            `json:"status"`
	DiskSizeGb        i64               `json:"diskSizeGb"`
	StorageBytes      i64               `json:"storageBytes"`
	StorageLocations  []string          `json:"storageLocations"`
	CreationTimestamp string            `json:"creationTimestamp"`
	SourceDisk        string            `json:"sourceDisk"`
	SnapshotType      string            `json:"snapshotType"`
	SelfLink          string            `json:"selfLink"`
	Labels            map[string]string `json:"labels"`
}

func (r *run) readSnapshots() (int, error) {
	var all []snapshot
	err := r.c.pages(r.ctx, call{api: apiCompute, perm: "compute.snapshots.list", path: r.projectPath() + "/global/snapshots", query: url.Values{"maxResults": {"500"}}},
		func(raw json.RawMessage) (string, error) { return listed(raw, &all) })
	if err != nil {
		return 0, err
	}
	for _, s := range all {
		loc := ""
		if len(s.StorageLocations) > 0 {
			loc = s.StorageLocations[0]
		}
		if r.inScope(loc) {
			r.snapshots = append(r.snapshots, s)
		}
	}
	return len(r.snapshots), nil
}

// ---- forwarding rules ----

type forwardingRule struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	IPAddress           string `json:"IPAddress"`
	IPProtocol          string `json:"IPProtocol"`
	PortRange           string `json:"portRange"`
	Target              string `json:"target"`
	BackendService      string `json:"backendService"`
	LoadBalancingScheme string `json:"loadBalancingScheme"`
	Region              string `json:"region"`
	CreationTimestamp   string `json:"creationTimestamp"`
	SelfLink            string `json:"selfLink"`
}

func (r *run) readForwardingRules() (int, error) {
	var all []forwardingRule
	err := r.c.pages(r.ctx, call{api: apiCompute, perm: "compute.forwardingRules.list", path: r.projectPath() + "/aggregated/forwardingRules", query: listQuery()},
		func(raw json.RawMessage) (string, error) { return aggregated(raw, "forwardingRules", &all) })
	if err != nil {
		return 0, err
	}
	err = r.c.pages(r.ctx, call{api: apiCompute, perm: "compute.globalForwardingRules.list", path: r.projectPath() + "/global/forwardingRules", query: url.Values{"maxResults": {"500"}}},
		func(raw json.RawMessage) (string, error) { return listed(raw, &all) })
	if err != nil {
		return 0, err
	}
	for _, f := range all {
		if r.inScope(lastPart(f.Region)) {
			r.rules = append(r.rules, f)
		}
	}
	return len(r.rules), nil
}
