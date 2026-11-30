package upcloud

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// The structs in this file list only the fields CostMap needs. Everything else in an API answer is dropped while
// decoding, in particular the server field remote_access_password and the connection strings, passwords and users of
// managed databases.

// yesNo decodes the "yes"/"no" strings of the legacy endpoints and the real booleans of the managed services.
// A missing field is false.
type yesNo bool

// UnmarshalJSON implements json.Unmarshaler.
func (b *yesNo) UnmarshalJSON(data []byte) error {
	switch strings.ToLower(strings.Trim(string(bytes.TrimSpace(data)), `"`)) {
	case "yes", "true", "1", "on":
		*b = true
	default:
		*b = false
	}
	return nil
}

// number decodes a JSON number, a number inside a string ("1024") or null. Set is false for null, an empty string or
// anything that is not a finite number.
type number struct {
	V   float64
	Set bool
}

// UnmarshalJSON implements json.Unmarshaler.
func (n *number) UnmarshalJSON(data []byte) error {
	*n = number{}
	s := strings.TrimSpace(strings.Trim(string(bytes.TrimSpace(data)), `"`))
	if s == "" || s == "null" {
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v != v || v > 1e300 || v < -1e300 {
		return nil
	}
	*n = number{V: v, Set: true}
	return nil
}

// text decodes a JSON string or number into a string ("0" and 0 both give "0").
type text string

// UnmarshalJSON implements json.Unmarshaler.
func (t *text) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) > 0 && data[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return nil
		}
		*t = text(s)
		return nil
	}
	if string(data) == "null" {
		*t = ""
		return nil
	}
	*t = text(data)
	return nil
}

// stamp decodes a time given as Unix seconds (servers) or as an RFC 3339 string (storages, managed services).
type stamp struct{ T *time.Time }

// UnmarshalJSON implements json.Unmarshaler.
func (s *stamp) UnmarshalJSON(data []byte) error {
	s.T = nil
	raw := strings.Trim(string(bytes.TrimSpace(data)), `"`)
	if raw == "" || raw == "null" {
		return nil
	}
	if sec, err := strconv.ParseInt(raw, 10, 64); err == nil {
		if sec > 0 && sec < 1<<40 {
			t := time.Unix(sec, 0).UTC()
			s.T = &t
		}
		return nil
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		t = t.UTC()
		s.T = &t
	}
	return nil
}

// label is one key and value of a resource.
type label struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// labels decodes both label shapes: a plain array, and the server form {"label":[...]}.
type labels []label

// UnmarshalJSON implements json.Unmarshaler.
func (l *labels) UnmarshalJSON(data []byte) error {
	*l = nil
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return nil
	}
	var list []label
	switch data[0] {
	case '[':
		if json.Unmarshal(data, &list) != nil {
			return nil
		}
	case '{':
		var wrapped struct {
			Label []label `json:"label"`
		}
		if json.Unmarshal(data, &wrapped) != nil {
			return nil
		}
		list = wrapped.Label
	}
	*l = list
	return nil
}

type accountAnswer struct {
	Account struct {
		Username string `json:"username"`
	} `json:"account"`
}

// accountListAnswer is GET /1.3/account/list: the main account and its sub-accounts.
type accountListAnswer struct {
	Accounts struct {
		Account []struct {
			Type     string `json:"type"` // "main" or "sub"
			Username string `json:"username"`
		} `json:"account"`
	} `json:"accounts"`
}

// server is a list item of GET /1.3/server merged with the detail of GET /1.3/server/{uuid}.
type server struct {
	UUID           string `json:"uuid"`
	Title          string `json:"title"`
	Hostname       string `json:"hostname"`
	Zone           string `json:"zone"`
	State          string `json:"state"`
	Plan           string `json:"plan"`
	CoreNumber     number `json:"core_number"`
	MemoryAmount   number `json:"memory_amount"`
	Created        stamp  `json:"created"`
	License        number `json:"license"`
	SimpleBackup   string `json:"simple_backup"`
	PlanIPv4Bytes  number `json:"plan_ipv4_bytes"`
	PlanIPv6Bytes  number `json:"plan_ipv6_bytes"`
	Labels         labels `json:"labels"`
	Firewall       string `json:"firewall"`
	StorageDevices struct {
		Device []storageDevice `json:"storage_device"`
	} `json:"storage_devices"`
	IPAddresses struct {
		Address []serverAddress `json:"ip_address"`
	} `json:"ip_addresses"`

	detailed bool // the detail call succeeded
}

type storageDevice struct {
	Storage    string `json:"storage"`
	Type       string `json:"type"`
	PartOfPlan yesNo  `json:"part_of_plan"`
}

type serverAddress struct {
	Access  string `json:"access"`
	Address string `json:"address"`
	Family  string `json:"family"`
}

type storage struct {
	UUID       string `json:"uuid"`
	Title      string `json:"title"`
	Type       string `json:"type"`
	Tier       string `json:"tier"`
	Size       number `json:"size"`
	Zone       string `json:"zone"`
	State      string `json:"state"`
	Encrypted  yesNo  `json:"encrypted"`
	Created    stamp  `json:"created"`
	PartOfPlan yesNo  `json:"part_of_plan"`
	Origin     string `json:"origin"`
	Labels     labels `json:"labels"`
}

type ipAddress struct {
	Address     string `json:"address"`
	Access      string `json:"access"`
	Family      string `json:"family"`
	PartOfPlan  yesNo  `json:"part_of_plan"`
	Floating    yesNo  `json:"floating"`
	IsDelegated yesNo  `json:"is_delegated"`
	Server      string `json:"server"`
	Zone        string `json:"zone"`
}

type network struct {
	UUID       string `json:"uuid"`
	Name       string `json:"name"`
	Type       string `json:"type"`
	Zone       string `json:"zone"`
	Router     string `json:"router"`
	IPNetworks struct {
		Network []struct {
			Address string `json:"address"`
		} `json:"ip_network"`
	} `json:"ip_networks"`
	Servers struct {
		Server []struct {
			UUID string `json:"uuid"`
		} `json:"server"`
	} `json:"servers"`
	Labels labels `json:"labels"`
}

type router struct {
	UUID             string `json:"uuid"`
	Name             string `json:"name"`
	Type             string `json:"type"`
	AttachedNetworks struct {
		Network []struct {
			UUID string `json:"uuid"`
		} `json:"network"`
	} `json:"attached_networks"`
	Labels labels `json:"labels"`
}

type gateway struct {
	UUID             string   `json:"uuid"`
	Name             string   `json:"name"`
	Plan             string   `json:"plan"`
	Zone             string   `json:"zone"`
	Features         []string `json:"features"`
	ConfiguredStatus string   `json:"configured_status"`
	OperationalState string   `json:"operational_state"`
	Addresses        []struct {
		Address string `json:"address"`
	} `json:"addresses"`
	Created stamp  `json:"created_at"`
	Labels  labels `json:"labels"`
}

type loadBalancer struct {
	UUID             string `json:"uuid"`
	Name             string `json:"name"`
	Plan             string `json:"plan"`
	Zone             string `json:"zone"`
	ConfiguredStatus string `json:"configured_status"`
	OperationalState string `json:"operational_state"`
	Created          stamp  `json:"created_at"`
	Labels           labels `json:"labels"`
}

type database struct {
	UUID                   string `json:"uuid"`
	Name                   string `json:"name"`
	Title                  string `json:"title"`
	Plan                   string `json:"plan"`
	Type                   string `json:"type"`
	Zone                   string `json:"zone"`
	State                  string `json:"state"`
	NodeCount              number `json:"node_count"`
	AdditionalDiskSpaceGiB number `json:"additional_disk_space_gib"`
	Powered                *bool  `json:"powered"`
	Created                stamp  `json:"create_time"`
	Labels                 labels `json:"labels"`
}

type objectStorage struct {
	UUID             string `json:"uuid"`
	Name             string `json:"name"`
	Region           string `json:"region"`
	ConfiguredStatus string `json:"configured_status"`
	OperationalState string `json:"operational_state"`
	Usage            *struct {
		TotalSizeBytes number `json:"total_size_bytes"`
		TotalObjects   number `json:"total_objects"`
	} `json:"usage"`
	Created stamp  `json:"created_at"`
	Labels  labels `json:"labels"`
}

type cluster struct {
	UUID       string      `json:"uuid"`
	Name       string      `json:"name"`
	Plan       string      `json:"plan"`
	Zone       string      `json:"zone"`
	State      string      `json:"state"`
	NodeGroups []nodeGroup `json:"node_groups"`
	Labels     labels      `json:"labels"`
}

type nodeStorage struct {
	StorageSize number `json:"storage_size"`
	StorageTier string `json:"storage_tier"`
}

type nodeGroup struct {
	Name            string       `json:"name"`
	Count           number       `json:"count"`
	Plan            string       `json:"plan"`
	State           string       `json:"state"`
	CustomPlan      *nodeStorage `json:"custom_plan"`
	CloudNativePlan *nodeStorage `json:"cloud_native_plan"`
	GPUPlan         *nodeStorage `json:"gpu_plan"`
}

type fileStorage struct {
	UUID             string `json:"uuid"`
	Name             string `json:"name"`
	Zone             string `json:"zone"`
	SizeGiB          number `json:"size_gib"`
	ConfiguredStatus string `json:"configured_status"`
	OperationalState string `json:"operational_state"`
	Created          stamp  `json:"created_at"`
	Labels           labels `json:"labels"`
}

type plan struct {
	Name             string `json:"name"`
	Family           string `json:"family"`
	PublicTrafficOut number `json:"public_traffic_out"`
	CoreNumber       number `json:"core_number"`
	MemoryAmount     number `json:"memory_amount"` // MB
	CurrentOffering  yesNo  `json:"current_offering"`
}

// inventory is everything one scan read about the account, before prices are applied.
type inventory struct {
	servers      []server
	storages     []storage
	ips          []ipAddress
	networks     []network
	routers      []router
	gateways     []gateway
	lbs          []loadBalancer
	databases    []database
	objects      []objectStorage
	clusters     []cluster
	fileStorages []fileStorage
}

// zones returns the zones of all resources that need a zone price, sorted and without duplicates.
func (inv *inventory) zones() []string {
	set := map[string]bool{}
	add := func(z string) {
		if z != "" {
			set[z] = true
		}
	}
	for _, x := range inv.servers {
		add(x.Zone)
	}
	for _, x := range inv.storages {
		add(x.Zone)
	}
	for _, x := range inv.ips {
		add(x.Zone)
	}
	for _, x := range inv.gateways {
		add(x.Zone)
	}
	for _, x := range inv.lbs {
		add(x.Zone)
	}
	for _, x := range inv.databases {
		add(x.Zone)
	}
	for _, x := range inv.clusters {
		add(x.Zone)
	}
	for _, x := range inv.fileStorages {
		add(x.Zone)
	}
	return sortedKeys(set)
}

// empty reports whether the inventory holds nothing that needs a price.
func (inv *inventory) empty() bool {
	return len(inv.servers)+len(inv.storages)+len(inv.ips)+len(inv.networks)+len(inv.routers)+len(inv.gateways)+
		len(inv.lbs)+len(inv.databases)+len(inv.objects)+len(inv.clusters)+len(inv.fileStorages) == 0
}
