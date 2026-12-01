package gcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Service ids of the Cloud Billing catalog (public, the same for every customer).
const (
	svcCompute = "6F81-5844-456A" // Compute Engine
	svcSQL     = "9662-B51E-5089" // Cloud SQL
	svcStorage = "95FF-2EF5-5EA1" // Cloud Storage
	svcGKE     = "CCD8-9BF1-090E" // Kubernetes Engine
	// svcNetworking holds the SKUs Google moved out of Compute Engine: external IP addresses, load balancing and
	// forwarding rules. CostMap looks in both.
	svcNetworking = "E505-1604-58F8" // Networking
)

// anyRegion, as a region of a lookup, accepts a SKU of any region, but only when every match has the same price.
const anyRegion = "*"

var serviceNames = map[string]string{svcCompute: "Compute Engine", svcSQL: "Cloud SQL", svcStorage: "Cloud Storage", svcGKE: "Kubernetes Engine",
	svcNetworking: "Networking"}

const (
	cacheVersion = 1
	cacheMaxAge  = 7 * 24 * time.Hour
)

// sku is the part of a catalog SKU CostMap keeps: its on-demand list price in USD per usage unit.
type sku struct {
	ID      string   `json:"id"`
	Desc    string   `json:"d"`
	Family  string   `json:"f,omitempty"`
	Group   string   `json:"g,omitempty"`
	Regions []string `json:"r,omitempty"`
	Unit    string   `json:"u"`              // usage unit: "h", "GiBy.h", "GiBy.mo", ...
	Price   float64  `json:"p"`              // USD per usage unit, the first tier above zero
	Free    float64  `json:"free,omitempty"` // units of a free tier before Price applies
}

func (s *sku) lower() string { return strings.ToLower(s.Desc) }

func (s *sku) inRegion(region string) bool {
	for _, r := range s.Regions {
		if r == region {
			return true
		}
	}
	return false
}

// source is the Source text of a cost line priced with this SKU.
func (s *sku) source() string { return "Cloud Billing catalog, SKU " + s.ID + ": " + s.Desc }

type cachedList struct {
	Version int    `json:"version"`
	Service string `json:"service"`
	Fetched string `json:"fetched"` // RFC 3339
	SKUs    []sku  `json:"skus"`
}

// catalog reads the price lists of the services it is asked about, once per scan, from the disk cache or the API.
type catalog struct {
	ctx     context.Context
	c       *client
	dir     string // empty: no disk cache
	refresh bool
	now     time.Time
	lists   map[string][]sku
	fetched map[string]string // service -> date of the list (YYYY-MM-DD)
	errs    map[string]error
	used    map[string]bool // services whose prices went into a line
	// services maps the lower-case display names of the catalog's services to their ids (serviceID).
	services    map[string]string
	servicesErr error
	names       map[string]string // display names of the services found with serviceID
}

// nameOf is the display name of a catalog service.
func (cat *catalog) nameOf(svc string) string {
	if n, ok := serviceNames[svc]; ok {
		return n
	}
	if n, ok := cat.names[svc]; ok {
		return n
	}
	return "service " + svc
}

func newCatalog(ctx context.Context, c *client, cacheDir string, refresh bool, now time.Time) *catalog {
	dir := ""
	if cacheDir != "" {
		dir = filepath.Join(cacheDir, "gcp-catalog")
	}
	return &catalog{ctx: ctx, c: c, dir: dir, refresh: refresh, now: now, lists: map[string][]sku{}, fetched: map[string]string{},
		errs: map[string]error{}, used: map[string]bool{}, names: map[string]string{}}
}

// list returns the SKUs of a service.
func (cat *catalog) list(svc string) ([]sku, error) {
	if l, ok := cat.lists[svc]; ok {
		return l, nil
	}
	if err, ok := cat.errs[svc]; ok {
		return nil, err
	}
	if !cat.refresh {
		if l, date, ok := cat.readCache(svc); ok {
			cat.lists[svc], cat.fetched[svc] = l, date
			return l, nil
		}
	}
	l, err := cat.fetch(svc)
	if err != nil && svc == svcNetworking && (isNotFound(err) || strings.Contains(err.Error(), "has no on-demand USD prices")) {
		// Networking is searched next to Compute Engine; a catalog without it is not a failure.
		l, err = []sku{}, nil
	}
	if err != nil {
		cat.errs[svc] = err
		return nil, err
	}
	cat.lists[svc], cat.fetched[svc] = l, cat.now.Format("2006-01-02")
	cat.writeCache(svc, l)
	return l, nil
}

func (cat *catalog) path(svc string) string { return filepath.Join(cat.dir, svc+"-USD.json") }

func (cat *catalog) readCache(svc string) ([]sku, string, bool) {
	if cat.dir == "" {
		return nil, "", false
	}
	b, err := os.ReadFile(cat.path(svc))
	if err != nil {
		return nil, "", false
	}
	var cl cachedList
	if json.Unmarshal(b, &cl) != nil || cl.Version != cacheVersion || cl.Service != svc || (len(cl.SKUs) == 0 && svc != svcNetworking) {
		return nil, "", false
	}
	t, err := time.Parse(time.RFC3339, cl.Fetched)
	if err != nil || cat.now.Sub(t) > cacheMaxAge || t.After(cat.now.Add(time.Hour)) {
		return nil, "", false
	}
	return cl.SKUs, t.UTC().Format("2006-01-02"), true
}

// writeCache stores a list next to the AWS price lists (0600 file in a 0700 folder). A failure only costs a fetch
// next time.
func (cat *catalog) writeCache(svc string, l []sku) {
	if cat.dir == "" {
		return
	}
	if err := os.MkdirAll(cat.dir, 0o700); err != nil {
		return
	}
	b, err := json.Marshal(cachedList{Version: cacheVersion, Service: svc, Fetched: cat.now.Format(time.RFC3339), SKUs: l})
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(cat.dir, ".tmp-*")
	if err != nil {
		return
	}
	_, werr := tmp.Write(b)
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Chmod(tmp.Name(), 0o600) != nil || os.Rename(tmp.Name(), cat.path(svc)) != nil {
		_ = os.Remove(tmp.Name())
	}
}

// apiSKU is a SKU as the Cloud Billing catalog answers it (services.skus.list).
type apiSKU struct {
	SkuID       string `json:"skuId"`
	Description string `json:"description"`
	Category    struct {
		ResourceFamily string `json:"resourceFamily"`
		ResourceGroup  string `json:"resourceGroup"`
		UsageType      string `json:"usageType"`
	} `json:"category"`
	ServiceRegions []string `json:"serviceRegions"`
	PricingInfo    []struct {
		PricingExpression struct {
			UsageUnit       string  `json:"usageUnit"`
			DisplayQuantity float64 `json:"displayQuantity"`
			TieredRates     []struct {
				StartUsageAmount float64 `json:"startUsageAmount"`
				UnitPrice        struct {
					CurrencyCode string `json:"currencyCode"`
					Units        string `json:"units"`
					Nanos        int64  `json:"nanos"`
				} `json:"unitPrice"`
			} `json:"tieredRates"`
		} `json:"pricingExpression"`
	} `json:"pricingInfo"`
}

// reduce keeps the on-demand list price of a SKU in USD. ok is false for SKUs CostMap never prices with (commitments,
// Spot, other currencies, no paid tier).
func (a *apiSKU) reduce() (sku, bool) {
	if a.Category.UsageType != "OnDemand" || len(a.PricingInfo) == 0 {
		return sku{}, false
	}
	pe := a.PricingInfo[0].PricingExpression
	for _, t := range pe.TieredRates {
		if t.UnitPrice.CurrencyCode != "" && t.UnitPrice.CurrencyCode != currency {
			return sku{}, false
		}
		units, err := strconv.ParseFloat(strings.TrimSpace(t.UnitPrice.Units), 64)
		if err != nil && strings.TrimSpace(t.UnitPrice.Units) != "" {
			return sku{}, false
		}
		v := units + float64(t.UnitPrice.Nanos)/1e9
		if !(v > 0) {
			continue
		}
		if pe.DisplayQuantity > 0 && pe.DisplayQuantity != 1 {
			v /= pe.DisplayQuantity
		}
		return sku{ID: a.SkuID, Desc: oneLine(a.Description), Family: a.Category.ResourceFamily, Group: a.Category.ResourceGroup,
			Regions: a.ServiceRegions, Unit: pe.UsageUnit, Price: v, Free: t.StartUsageAmount}, true
	}
	return sku{}, false
}

// fetch reads a service's SKUs from the API: public list prices, which need no permission beyond signing in.
func (cat *catalog) fetch(svc string) ([]sku, error) {
	var out []sku
	err := cat.c.pages(cat.ctx, call{api: apiBilling, path: "/services/" + url.PathEscape(svc) + "/skus",
		query: url.Values{"currencyCode": {currency}, "pageSize": {"5000"}}},
		func(raw json.RawMessage) (string, error) {
			var page struct {
				SKUs          []apiSKU `json:"skus"`
				NextPageToken string   `json:"nextPageToken"`
			}
			if err := json.Unmarshal(raw, &page); err != nil {
				return "", err
			}
			for i := range page.SKUs {
				if s, ok := page.SKUs[i].reduce(); ok {
					out = append(out, s)
				}
			}
			return page.NextPageToken, nil
		})
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, errors.New("the catalog of " + cat.nameOf(svc) + " has no on-demand USD prices")
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// find returns the SKU of a service that matches in the first of the regions that has one (see findBest).
func (cat *catalog) find(svc string, regions []string, match func(s *sku) bool) (sku, string) {
	return cat.findBest([]string{svc}, regions, match, nil)
}

// findBest looks in the SKUs of the given services, region by region in the order given (anyRegion: every region).
// Among the matches of a region, rank (lower is better; nil: all equal) keeps the best ones, for example the exact
// description before a longer one. Several best matches with different prices are ambiguous: reason says so and
// nothing is returned. A miss returns a zero SKU and an empty reason; a catalog that could not be read returns its
// reason when nothing was found in the others.
func (cat *catalog) findBest(svcs []string, regions []string, match func(s *sku) bool, rank func(s *sku) int) (sku, string) {
	var lists [][]sku
	failed := ""
	for _, svc := range svcs {
		l, err := cat.list(svc)
		if err != nil {
			if failed == "" {
				failed = "The list prices of " + cat.nameOf(svc) + " could not be read (see \"Not scanned\")."
			}
			continue
		}
		lists = append(lists, l)
	}
	for _, reg := range regions {
		var hits []sku
		for _, l := range lists {
			for i := range l {
				if (reg == anyRegion || l[i].inRegion(reg)) && match(&l[i]) {
					hits = append(hits, l[i])
				}
			}
		}
		if len(hits) == 0 {
			continue
		}
		if rank != nil {
			best := rank(&hits[0])
			for i := range hits {
				if r := rank(&hits[i]); r < best {
					best = r
				}
			}
			kept := hits[:0:0]
			for i := range hits {
				if rank(&hits[i]) == best {
					kept = append(kept, hits[i])
				}
			}
			hits = kept
		}
		for _, h := range hits[1:] {
			if h.Price != hits[0].Price {
				what := cat.nameOf(svcs[0])
				if reg == anyRegion {
					return sku{}, fmt.Sprintf("No list price of %s for this region, and the prices of other regions differ.", what)
				}
				return sku{}, fmt.Sprintf("Several list prices of %s match (SKUs %s and %s); CostMap does not guess between them.",
					what, hits[0].ID, h.ID)
			}
		}
		for _, svc := range svcs {
			cat.used[svc] = true
		}
		return hits[0], ""
	}
	return sku{}, failed
}

// date is the date of the oldest price list that went into a line, YYYY-MM-DD.
func (cat *catalog) date() string {
	d := ""
	for svc := range cat.used {
		if f := cat.fetched[svc]; f != "" && (d == "" || f < d) {
			d = f
		}
	}
	return d
}

func (cat *catalog) count() int {
	n := 0
	for _, l := range cat.lists {
		n += len(l)
	}
	return n
}

// problem describes the price lists that could not be read, "" when all could.
func (cat *catalog) problem() string {
	var svcs []string
	for s := range cat.errs {
		svcs = append(svcs, s)
	}
	if len(svcs) == 0 {
		return ""
	}
	sort.Strings(svcs)
	err := cat.errs[svcs[0]]
	names := make([]string, len(svcs))
	for i, s := range svcs {
		names[i] = cat.nameOf(s)
	}
	what := "The list prices of " + strings.Join(names, ", ") + " could not be read, so those resources are listed without a price."
	if isDisabled(err) {
		if cat.c != nil && cat.c.quotaNow() != "" {
			return what + " The price catalog needs only the Cloud Billing API, enabled in the quota project " + cat.c.quotaNow() +
				": " + EnableURL("cloudbilling.googleapis.com", cat.c.quotaNow()) + " To leave the scanned project unchanged, use a project " +
				"of your own as the quota project (Settings → Google Cloud → quota project, or costmap accounts set ACCOUNT_ID " +
				"--quota-project PROJECT_ID), where you can enable the Cloud Billing API. The next scan reads the prices again."
		}
		return what + " " + disabledText(cat.c, "", err, "(the project of the service account; the price catalog needs no permission, only the enabled API)")
	}
	return what + " " + err.Error()
}

// serviceID finds the id of a catalog service by its display name ("Backup for GKE", "Cloud Run"), from
// services.list, cached like the price lists. ok is false when the list cannot be read or has no such service.
func (cat *catalog) serviceID(name string) (string, bool) {
	if cat.services == nil {
		cat.services = map[string]string{}
		if !cat.readServices() {
			if err := cat.fetchServices(); err != nil {
				cat.servicesErr = err
			}
		}
	}
	id, ok := cat.services[strings.ToLower(name)]
	if ok {
		cat.names[id] = name
	}
	return id, ok
}

type cachedServices struct {
	Version  int               `json:"version"`
	Fetched  string            `json:"fetched"`
	Services map[string]string `json:"services"` // lower-case display name -> id
}

func (cat *catalog) readServices() bool {
	if cat.dir == "" || cat.refresh {
		return false
	}
	b, err := os.ReadFile(filepath.Join(cat.dir, "services.json"))
	if err != nil {
		return false
	}
	var cs cachedServices
	if json.Unmarshal(b, &cs) != nil || cs.Version != cacheVersion || len(cs.Services) == 0 {
		return false
	}
	t, err := time.Parse(time.RFC3339, cs.Fetched)
	if err != nil || cat.now.Sub(t) > cacheMaxAge {
		return false
	}
	cat.services = cs.Services
	return true
}

func (cat *catalog) fetchServices() error {
	err := cat.c.pages(cat.ctx, call{api: apiBilling, path: "/services", query: url.Values{"pageSize": {"5000"}}},
		func(raw json.RawMessage) (string, error) {
			var page struct {
				Services []struct {
					ServiceID   string `json:"serviceId"`
					DisplayName string `json:"displayName"`
				} `json:"services"`
				NextPageToken string `json:"nextPageToken"`
			}
			if err := json.Unmarshal(raw, &page); err != nil {
				return "", err
			}
			for _, s := range page.Services {
				if s.ServiceID != "" && s.DisplayName != "" {
					cat.services[strings.ToLower(s.DisplayName)] = s.ServiceID
				}
			}
			return page.NextPageToken, nil
		})
	if err != nil {
		return err
	}
	if cat.dir != "" && os.MkdirAll(cat.dir, 0o700) == nil {
		if b, err := json.Marshal(cachedServices{Version: cacheVersion, Fetched: cat.now.Format(time.RFC3339), Services: cat.services}); err == nil {
			_ = os.WriteFile(filepath.Join(cat.dir, "services.json"), b, 0o600)
		}
	}
	return nil
}
