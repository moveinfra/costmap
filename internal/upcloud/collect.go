package upcloud

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"sync"
	"time"

	"github.com/moveinfra/costmap/internal/model"
)

// inUse reports whether a list has to be read. It is skipped only when the resource-usage answer was read, has the
// counter, and the counter is zero.
func inUse(usage map[string]number, key string) bool {
	if usage == nil {
		return true
	}
	n, ok := usage[key]
	return !ok || !n.Set || n.V > 0
}

// each runs fn(i) for i in [0, n) with at most workers calls at a time.
func each(ctx context.Context, n, workers int, fn func(i int)) {
	if workers < 1 {
		workers = 1
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, workers)
	for i := 0; i < n; i++ {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			fn(i)
		}(i)
	}
	wg.Wait()
}

// collect reads the inventory. Every failed list is a gap; the other lists are still read.
func (r *run) collect(usage map[string]number) *inventory {
	ctx, c := r.ctx, r.c
	inv := &inventory{}

	// Servers: the list, then one detail call per server for its storage devices and addresses.
	listed := r.step("servers", func() (int, error) {
		list, err := paged(func(q url.Values) ([]server, error) {
			var a struct {
				Servers struct {
					Server []server `json:"server"`
				} `json:"servers"`
			}
			err := c.get(ctx, "/1.3/server", q, &a)
			return a.Servers.Server, err
		}, func(s server) string { return s.UUID })
		inv.servers = list
		return len(list), err
	})
	r.complete[kindServer.id] = listed
	if len(inv.servers) > 0 {
		r.step("server details", func() (int, error) {
			errs := make([]error, len(inv.servers))
			each(ctx, len(inv.servers), r.p.workers, func(i int) {
				uuid := inv.servers[i].UUID
				if uuid == "" {
					return
				}
				var a struct {
					Server server `json:"server"`
				}
				if err := c.get(ctx, "/1.3/server/"+url.PathEscape(uuid), nil, &a); err != nil {
					errs[i] = err
					return
				}
				a.Server.UUID = uuid
				a.Server.detailed = true
				inv.servers[i] = a.Server
			})
			failed, ok := 0, 0
			var first error
			for _, err := range errs {
				if err != nil {
					failed++
					if first == nil {
						first = err
					}
				} else {
					ok++
				}
			}
			if failed > 0 {
				return ok, fmt.Errorf("details of %d of %d servers could not be read, so their storage devices are not linked to them: %w", failed, len(errs), first)
			}
			return ok, nil
		})
	}

	// Storages: only the account's own (disks, backups, custom images).
	listed = r.step("storages", func() (int, error) {
		list, err := paged(func(q url.Values) ([]storage, error) {
			var a struct {
				Storages struct {
					Storage []storage `json:"storage"`
				} `json:"storages"`
			}
			err := c.get(ctx, "/1.3/storage/private", q, &a)
			return a.Storages.Storage, err
		}, func(s storage) string { return s.UUID })
		inv.storages = list
		return len(list), err
	})
	r.complete[kindStorage.id], r.complete[kindBackup.id], r.complete[kindTemplate.id] = listed, listed, listed

	r.complete[kindIP.id] = r.step("ip addresses", func() (int, error) {
		var a struct {
			IPAddresses struct {
				IPAddress []ipAddress `json:"ip_address"`
			} `json:"ip_addresses"`
		}
		if err := c.get(ctx, "/1.3/ip_address", nil, &a); err != nil {
			return 0, err
		}
		for _, ip := range a.IPAddresses.IPAddress {
			if ip.Address != "" {
				inv.ips = append(inv.ips, ip)
			}
		}
		return len(inv.ips), nil
	})

	// Networks: the list holds every shared public and utility network; only the account's private ones are kept.
	if r.wanted(usage, "networks", "private networks") {
		r.step("private networks", func() (int, error) {
			var a struct {
				Networks struct {
					Network []network `json:"network"`
				} `json:"networks"`
			}
			if err := c.get(ctx, "/1.3/network", nil, &a); err != nil {
				return 0, err
			}
			for _, n := range a.Networks.Network {
				if n.Type == "private" {
					inv.networks = append(inv.networks, n)
				}
			}
			return len(inv.networks), nil
		})
	}
	// Routers: those of type "service" belong to UpCloud and are hidden.
	if r.wanted(usage, "routers", "routers") {
		r.step("routers", func() (int, error) {
			var a struct {
				Routers struct {
					Router []router `json:"router"`
				} `json:"routers"`
			}
			if err := c.get(ctx, "/1.3/router", nil, &a); err != nil {
				return 0, err
			}
			for _, x := range a.Routers.Router {
				if x.Type != "service" {
					inv.routers = append(inv.routers, x)
				}
			}
			return len(inv.routers), nil
		})
	}

	if r.wanted(usage, "network_gateways", "gateways") {
		r.complete[kindGateway.id] = r.step("gateways", func() (int, error) {
			var err error
			inv.gateways, err = pagedArray(ctx, c, "/1.3/gateway", func(x gateway) string { return x.UUID })
			return len(inv.gateways), err
		})
	} else {
		r.complete[kindGateway.id] = true
	}
	if r.wanted(usage, "load_balancers", "load balancers") {
		r.complete[kindLB.id] = r.step("load balancers", func() (int, error) {
			var err error
			inv.lbs, err = pagedArray(ctx, c, "/1.3/load-balancer", func(x loadBalancer) string { return x.UUID })
			return len(inv.lbs), err
		})
	} else {
		r.complete[kindLB.id] = true
	}
	if r.wanted(usage, "managed_databases", "databases") {
		r.complete[kindDatabase.id] = r.step("databases", func() (int, error) {
			var err error
			inv.databases, err = pagedArray(ctx, c, "/1.3/database", func(x database) string { return x.UUID })
			return len(inv.databases), err
		})
	} else {
		r.complete[kindDatabase.id] = true
	}
	if r.wanted(usage, "managed_object_storages", "object storage") {
		r.complete[kindObject.id] = r.step("object storage", func() (int, error) {
			var err error
			inv.objects, err = pagedArray(ctx, c, "/1.3/object-storage-2", func(x objectStorage) string { return x.UUID })
			return len(inv.objects), err
		})
	} else {
		r.complete[kindObject.id] = true
	}
	if r.wanted(usage, "managed_kubernetes", "kubernetes") {
		r.complete[kindCluster.id] = r.step("kubernetes", func() (int, error) {
			// The Kubernetes list has no pagination parameters.
			if err := c.get(ctx, "/1.3/kubernetes", nil, &inv.clusters); err != nil {
				return 0, err
			}
			return len(inv.clusters), nil
		})
		if len(inv.clusters) > 0 {
			r.step("kubernetes node groups", func() (int, error) {
				failed, groups := 0, 0
				var first error
				for i := range inv.clusters {
					cl := &inv.clusters[i]
					if cl.UUID == "" {
						continue
					}
					var ng []nodeGroup
					if err := c.get(ctx, "/1.3/kubernetes/"+url.PathEscape(cl.UUID)+"/node-groups", nil, &ng); err != nil {
						failed++
						if first == nil {
							first = err
						}
					} else {
						cl.NodeGroups = ng // the dedicated call wins over the copy inside the cluster list
					}
					groups += len(cl.NodeGroups)
				}
				if failed > 0 {
					return groups + 1, fmt.Errorf("node groups of %d of %d clusters could not be read; the copy in the cluster list is used: %w", failed, len(inv.clusters), first)
				}
				return groups, nil
			})
		}
	} else {
		r.complete[kindCluster.id] = true
	}
	if r.wanted(usage, "file_storages", "file storage") {
		r.step("file storage", func() (int, error) {
			var err error
			inv.fileStorages, err = pagedArray(ctx, c, "/1.3/file-storage", func(x fileStorage) string { return x.UUID })
			return len(inv.fileStorages), err
		})
	}

	// Services that exist in the account but that CostMap does not read yet: say so instead of hiding them.
	for _, s := range []struct{ key, name string }{
		{"managed_container_registries", "container registries"},
		{"managed_inferences", "managed inference services"},
		{"network_peerings", "network peerings"},
	} {
		if n, ok := usage[s.key]; ok && n.Set && n.V > 0 {
			r.scan.Gaps = append(r.scan.Gaps, model.Gap{Scope: "upcloud / " + s.name, Status: model.GapSkipped,
				Message: fmt.Sprintf("The account has %s %s. CostMap does not scan them yet, so they are in no total.", num(n.V), s.name)})
			r.event(s.name, "skipped", int(n.V), "not scanned yet")
		}
	}
	return inv
}

// wanted reports whether the list behind a resource-usage counter has to be read, and reports a skipped list.
func (r *run) wanted(usage map[string]number, key, scope string) bool {
	if inUse(usage, key) {
		return true
	}
	r.event(scope, "skipped", 0, "none in use")
	return false
}

// usage reads the monthly CPU and public network statistics of every server and stores them in Resource.Usage.
// The statistics API gives one summary per period and no time series; a value that cannot be parsed stays unset.
func (r *run) usage(servers []server, resources []model.Resource, now time.Time) {
	byID := map[string]*model.Resource{}
	for i := range resources {
		if resources[i].Kind == kindServer.id {
			byID[resources[i].ID] = &resources[i]
		}
	}
	r.info("server statistics", "Server utilisation was not read completely", func() (int, error) {
		results := make([]*model.Usage, len(servers))
		errs := make([]error, len(servers))
		each(r.ctx, len(servers), r.p.workers, func(i int) {
			results[i], errs[i] = r.serverUsage(&servers[i], now)
		})
		measured, failed := 0, 0
		var first error
		for i := range servers {
			if errs[i] != nil {
				failed++
				if first == nil {
					first = errs[i]
				}
			}
			if results[i] != nil {
				if res := byID[servers[i].UUID]; res != nil {
					res.Usage = results[i]
					measured++
				}
			}
		}
		if failed > 0 {
			return measured, fmt.Errorf("statistics of %d of %d servers could not be read completely: %w", failed, len(servers), first)
		}
		return measured, nil
	})
}

// serverUsage reads the statistics of one server. It returns nil when nothing could be measured.
func (r *run) serverUsage(s *server, now time.Time) (*model.Usage, error) {
	if s.UUID == "" {
		return nil, nil
	}
	base := "/1.3/server/" + url.PathEscape(s.UUID) + "/stats/"
	u := &model.Usage{Days: 30}
	if s.Created.T != nil {
		if age := int(math.Ceil(now.Sub(*s.Created.T).Hours() / 24)); age >= 1 && age < 30 {
			u.Days = age
		}
	}
	var firstErr error
	measured := false

	var cpu statAnswer
	if err := r.c.get(r.ctx, base+"cpu/monthly", nil, &cpu); err != nil {
		firstErr = err
	} else if v, ok := cpu.variable("CPU usage %"); ok {
		if avg, ok := statPercent(v.Average); ok {
			u.CPUAvg = &avg
			measured = true
		}
		if peak, ok := statPercent(v.Maximum); ok {
			u.CPUMax = &peak
			measured = true
		}
		if h, ok := statHours(v.Total); ok {
			u.Extra = map[string]float64{"cpu_hours": h}
			measured = true
			// UpCloud rounds the percentages to whole numbers, so a lightly used server reads "0 %". The CPU time
			// of the period is exact: average = CPU hours / (hours in the period x cores). The rounded peak says
			// nothing then (a peak cannot be below the average), so it is left unset rather than shown as 0 %.
			if cores := serverCores(s); cores > 0 {
				if avg, ok := cpuAverage(h, float64(u.Days)*24, cores); ok {
					u.CPUAvg = &avg
					if u.CPUMax != nil && *u.CPUMax < avg {
						u.CPUMax = nil
					}
				}
			}
		}
	}

	var net statAnswer
	if err := r.c.get(r.ctx, base+"network/bytes/public/monthly", nil, &net); err != nil {
		if firstErr == nil {
			firstErr = err
		}
	} else {
		if v, ok := net.variable("Out"); ok {
			if b, ok := statBytes(v.Total); ok {
				g := b / gib
				u.NetOutGB = &g
				measured = true
			}
		}
		if v, ok := net.variable("In"); ok {
			if b, ok := statBytes(v.Total); ok {
				g := b / gib
				u.NetInGB = &g
				measured = true
			}
		}
	}
	if !measured {
		return nil, firstErr
	}
	return u, firstErr
}
