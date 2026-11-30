package upcloud

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/moveinfra/costmap/internal/model"
)

// billedEntry is the billed amount of one resource in one month, summed over all groups of the billing summary in
// which its id appears.
type billedEntry struct {
	ID       string
	Amount   float64
	Hours    float64
	Category string // top-level key of the first group, e.g. "servers"
	Group    string // key of the first group, e.g. "server"
	Plan     string
	Zone     string
	SizeGiB  float64
}

// billingSummary is the decoded answer of GET /1.3/account/billing/summary/{YYYY-MM}.
type billingSummary struct {
	Currency string
	Total    float64
	HasTotal bool
	Entries  []billedEntry // in a stable order: category, group, position
	// Unassigned names the groups ("category.group") or categories that carry an amount parseBilling could not
	// assign to a resource: entries without a resource id, or a total_amount above the sum of the entries read.
	Unassigned []string
	// Unread names the groups whose shape parseBilling does not know and that state no total of their own, so it is
	// not known whether they carry an amount. They are named only when the amounts do not add up to the total.
	Unread []string
}

// billingTolerance is the difference between two billing amounts that is treated as rounding.
const billingTolerance = 0.005

// unassigned compares the account total with the sum of the amounts assigned to resources. diff is the total minus
// that sum (negative when the resources add up to more); it is 0 when the summary has no total or the two agree
// within billingTolerance.
func (b *billingSummary) unassigned() (diff float64) {
	if !b.HasTotal {
		return 0
	}
	sum := 0.0
	for _, e := range b.Entries {
		sum += e.Amount
	}
	if d := b.Total - sum; math.Abs(d) > billingTolerance {
		return d
	}
	return 0
}

// BilledNote is the account note of a scan that read the billing summary and whose amounts per resource add up to
// the total of the account. The header of the tree and of the page states the billed amount, so the note says only
// what the header does not. The demo data carries the same sentence.
const BilledNote = "The billed amount is UpCloud's billing summary for the whole account and includes resources deleted this month."

// SumNote starts the account note of a scan whose amounts per resource do not add up to the total of the account.
const SumNote = "The billed amount is the sum of the amounts UpCloud's billing summary gives per resource and includes resources deleted this month."

// note returns the account note about the billed amount, or "" when there is nothing to say.
//
// The billed amount CostMap shows is the sum of the amounts the summary gives per resource. When that sum is the
// total of the account (within rounding), the note is BilledNote and states no amount: the header has it. When the
// two differ, the header shows less or more than the account was billed, so the note states the total of the
// account, which is then written nowhere else, and how much of it is not assigned to a resource (reconcileNote).
// Without a total in the summary only the billing groups that could not be assigned are named.
func (b *billingSummary) note(period, currency string) string {
	extra := b.reconcileNote(currency)
	switch {
	case !b.HasTotal && extra == "":
		return ""
	case !b.HasTotal:
		return "UpCloud billing summary for " + period + ": " + extra
	case b.unassigned() != 0:
		return SumNote + " UpCloud's total for the whole account is " + billedAmount(b.Total, currency) + ". " + extra
	case extra != "":
		return BilledNote + " " + extra
	}
	return BilledNote
}

// billedAmount writes an amount of the billing summary as the header writes the billed amount: "€60.50".
func billedAmount(v float64, currency string) string {
	return model.Amount(model.FromFloat(v), currency)
}

// reconcileNote returns the sentence that says which part of the billing summary is not shown per resource, or ""
// when every amount is assigned and the amounts add up to the account total. "That total" is the total of the
// account, which note states in front of the sentence.
func (b *billingSummary) reconcileNote(currency string) string {
	groups := strings.Join(b.Unassigned, ", ")
	diff := b.unassigned()
	if diff == 0 {
		if groups == "" {
			return ""
		}
		return "Amounts in these billing groups are not assigned to a resource in CostMap: " + groups + "."
	}
	// The amounts do not add up: also name the groups that could not be read at all.
	if all := append(append([]string{}, b.Unassigned...), b.Unread...); len(all) > 0 {
		groups = strings.Join(all, ", ")
	}
	if diff < 0 {
		s := "The amounts per resource add up to " + billedAmount(-diff, currency) + " more than that total."
		if groups != "" {
			s += " Billing groups with amounts that are not assigned to a resource or could not be read: " + groups + "."
		}
		return s
	}
	s := billedAmount(diff, currency) + " of that total is not assigned to a resource in CostMap"
	if groups != "" {
		s += " (billing groups: " + groups + ")"
	}
	return s + "."
}

// parseBilling reads the billing summary without a fixed list of categories: every top-level key whose value is an
// object is a category, and every key inside it whose value is an object with "resources" is a group. An empty
// object (a month without charges) gives an empty summary. Amounts that cannot be assigned to a resource are not
// dropped silently: their groups are named in Unassigned.
func parseBilling(raw []byte) (*billingSummary, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, fmt.Errorf("unexpected billing summary: %w", err)
	}
	out := &billingSummary{}
	if v, ok := top["currency"]; ok {
		var cur string
		if json.Unmarshal(v, &cur) == nil {
			out.Currency = strings.ToUpper(strings.TrimSpace(cur))
		}
	}
	if v, ok := top["total_amount"]; ok {
		var n number
		if json.Unmarshal(v, &n) == nil && n.Set {
			out.Total, out.HasTotal = n.V, true
		}
	}
	type detail struct {
		Plan     string `json:"plan"`
		Zone     string `json:"zone"`
		Size     number `json:"size"`
		Billable number `json:"billable_size_gib"`
	}
	type entry struct {
		ResourceID text     `json:"resource_id"`
		Amount     number   `json:"amount"`
		Hours      number   `json:"hours"`
		Details    []detail `json:"details"`
	}
	index := map[string]int{}
	for _, category := range sortedKeys(top) {
		var groups map[string]json.RawMessage
		if json.Unmarshal(top[category], &groups) != nil {
			continue // not an object: currency, total_amount
		}
		var categoryTotal number
		if v, ok := groups["total_amount"]; ok {
			_ = json.Unmarshal(v, &categoryTotal)
		}
		categoryAssigned, groupNamed := 0.0, false
		for _, group := range sortedKeys(groups) {
			var obj map[string]json.RawMessage
			if json.Unmarshal(groups[group], &obj) != nil {
				continue // not an object: the total_amount of the category
			}
			var groupTotal number
			if v, ok := obj["total_amount"]; ok {
				_ = json.Unmarshal(v, &groupTotal)
			}
			var entries []entry
			rawEntries, hasEntries := obj["resources"]
			if !hasEntries || json.Unmarshal(rawEntries, &entries) != nil {
				// Not the known shape, so nothing in it is assigned to a resource.
				switch {
				case groupTotal.Set && math.Abs(groupTotal.V) > billingTolerance:
					out.Unassigned = append(out.Unassigned, category+"."+group)
					groupNamed = true
				case !groupTotal.Set && len(obj) > 0:
					out.Unread = append(out.Unread, category+"."+group)
				}
				continue
			}
			assigned, skipped := 0.0, 0.0
			for _, e := range entries {
				id := strings.TrimSpace(string(e.ResourceID))
				if !e.Amount.Set {
					continue
				}
				if id == "" {
					skipped += e.Amount.V
					continue
				}
				assigned += e.Amount.V
				i, ok := index[id]
				if !ok {
					i = len(out.Entries)
					index[id] = i
					out.Entries = append(out.Entries, billedEntry{ID: id, Category: category, Group: group})
				}
				be := &out.Entries[i]
				be.Amount += e.Amount.V
				if e.Hours.Set && e.Hours.V > be.Hours {
					be.Hours = e.Hours.V
				}
				// The last detail entry describes the newest configuration.
				for _, d := range e.Details {
					if d.Plan != "" {
						be.Plan = d.Plan
					}
					if d.Zone != "" {
						be.Zone = d.Zone
					}
					if d.Size.Set {
						be.SizeGiB = d.Size.V
					}
					if d.Billable.Set {
						be.SizeGiB = d.Billable.V
					}
				}
			}
			categoryAssigned += assigned
			if math.Abs(skipped) > billingTolerance || (groupTotal.Set && groupTotal.V-assigned > billingTolerance) {
				out.Unassigned = append(out.Unassigned, category+"."+group)
				groupNamed = true
			}
		}
		// A category total that no group explains, for example a group whose shape has neither "resources" nor a
		// total of its own.
		if !groupNamed && categoryTotal.Set && categoryTotal.V-categoryAssigned > billingTolerance {
			out.Unassigned = append(out.Unassigned, category)
		}
	}
	return out, nil
}

// billingKind maps a category and group of the billing summary to a resource kind. ok is false for groups CostMap
// does not know.
func billingKind(category, group string) (kind, bool) {
	switch category {
	case "servers":
		if group == "server" {
			return kindServer, true
		}
	case "storages":
		switch group {
		case "storage":
			return kindStorage, true
		case "backup":
			return kindBackup, true
		case "template":
			return kindTemplate, true
		}
	case "networks":
		if group == "ipv4_address" {
			return kindIP, true
		}
	case "managed_databases":
		return kindDatabase, true
	case "managed_object_storages":
		return kindObject, true
	case "managed_loadbalancers":
		return kindLB, true
	case "managed_kubernetes":
		return kindCluster, true
	case "network_gateways":
		return kindGateway, true
	}
	return kind{}, false
}

// billingKey is the id under which a resource appears in the billing summary: its uuid, or the address for an IP.
func billingKey(r *model.Resource) string {
	if r.Kind == kindIP.id {
		return strings.TrimPrefix(r.ID, "ip/")
	}
	return r.ID
}

// joinBilling sets Resource.Billed on every resource that has an entry in the summary and returns the entries
// without a matching resource as resources for Scan.Unseen. complete says for which kinds the inventory was read
// completely: only for those kinds a missing resource gets the state "deleted". The sentence still names the other
// possible cause, because a token of a restricted member may not see every resource of the account.
func joinBilling(resources []model.Resource, sum *billingSummary, period, fallbackCurrency string, complete map[string]bool) []model.Resource {
	currency := sum.Currency
	if currency == "" {
		currency = fallbackCurrency
	}
	byKey := map[string]int{}
	for i := range resources {
		byKey[billingKey(&resources[i])] = i
	}
	var unseen []model.Resource
	for _, e := range sum.Entries {
		billed := &model.Billed{Amount: model.FromFloat(e.Amount), Currency: currency, Hours: e.Hours, Period: period}
		if i, ok := byKey[e.ID]; ok {
			resources[i].Billed = billed
			continue
		}
		k, known := billingKind(e.Category, e.Group)
		if !known {
			label := strings.ReplaceAll(e.Group, "_", " ")
			k = kind{id: "upcloud.billed." + e.Group, label: "Billed: " + label, cat: model.Other}
		}
		id := e.ID
		if k.id == kindIP.id {
			id = ipID(e.ID)
		}
		r := newResource(k, id, "", e.Zone)
		if k.id == kindIP.id {
			r.Name, r.ShortID = e.ID, ""
		}
		r.Type = e.Plan
		r.Billed = billed
		r.Attrs["billing_group"] = e.Category + "." + e.Group
		if e.SizeGiB > 0 {
			r.Attrs["size_gib"] = num(e.SizeGiB)
		}
		if known && complete[k.id] {
			r.State = "deleted"
			r.NotPricedReason = "In the billing summary but not in the account now (deleted this month, or not visible to this token). Only the billed amount is known."
		} else {
			r.NotPricedReason = "In the billing summary but not in the inventory CostMap could read. Only the billed amount is known."
		}
		unseen = append(unseen, r)
	}
	sort.SliceStable(unseen, func(i, j int) bool {
		if unseen[i].Kind != unseen[j].Kind {
			return unseen[i].Kind < unseen[j].Kind
		}
		return unseen[i].Billed.Amount > unseen[j].Billed.Amount
	})
	return unseen
}
