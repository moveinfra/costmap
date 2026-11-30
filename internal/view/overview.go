package view

import (
	"sort"
	"strings"

	"github.com/moveinfra/costmap/internal/model"
)

// NodeZone is a row of Node.Zones and Tree.Zones: the resources of one zone (or region, for a resource without a
// zone) added up.
const NodeZone NodeKind = "zone"

// LabelNoZone names the resources that have neither a zone nor a region.
const LabelNoZone = "No zone"

// sum adds rows that are shown in one currency. The page never adds amounts up for an overview: it takes them
// from here.
type sum struct {
	monthly, upTo       model.Micros
	hasMonthly, hasUpTo bool
	convMonthly, convUp bool
	notPriced, count    int
	bases               map[string]bool
	badges              int
}

func (g *sum) add(n *Node) {
	if n.Monthly != nil {
		g.monthly += n.Monthly.Micro
		g.hasMonthly = true
		g.convMonthly = g.convMonthly || n.Monthly.Converted
	}
	if n.UpTo != nil {
		g.upTo += n.UpTo.Micro
		g.hasUpTo = true
		g.convUp = g.convUp || n.UpTo.Converted
	}
	g.notPriced += n.NotPriced
	if n.Kind == NodeResource {
		g.count++
		g.badges += len(n.Badges)
	} else {
		g.count += n.Count
	}
	if n.Basis != "" {
		if g.bases == nil {
			g.bases = map[string]bool{}
		}
		g.bases[n.Basis] = true
	}
}

// basis joins the basis words of the rows that were added, by the rule of the tree: the counted lines decide
// ("list", "usage", "mixed"); without one, why the amount is a known zero.
func (g *sum) basis() string {
	list, usage := g.bases["list"] || g.bases["mixed"], g.bases["usage"] || g.bases["mixed"]
	switch {
	case list && usage:
		return "mixed"
	case list:
		return "list"
	case usage:
		return "usage"
	case g.bases["included"]:
		return "included"
	case g.bases["free"]:
		return "free"
	}
	return ""
}

// apply writes the sum into a row. currency is empty when the rows that were added are not shown in one currency:
// the row then carries the counts alone, and no amount.
func (g *sum) apply(n *Node, currency string, total model.Micros) {
	n.Count, n.NotPriced = g.count, g.notPriced
	if currency == "" {
		return
	}
	if g.hasMonthly {
		n.Monthly = &Money{Micro: g.monthly, Currency: currency, Converted: g.convMonthly}
		if total > 0 {
			n.Share = float64(g.monthly) / float64(total)
		}
	}
	if g.hasUpTo {
		n.UpTo = &Money{Micro: g.upTo, Currency: currency, Converted: g.convUp}
	}
	n.Basis = g.basis()
}

// zonesOf adds up the resource rows below the given category rows by zone. Reference rows and cost lines are in no
// sum; a resource that is only in the "Not priced" group has no estimate and is left out.
func zonesOf(categories []*Node, currency string, total model.Micros) []*Node {
	sums := map[string]*sum{}
	var order []string
	for _, c := range categories {
		for _, k := range c.Children {
			for _, r := range k.Children {
				if r.Kind != NodeResource {
					continue
				}
				z := r.Zone
				if z == "" {
					z = LabelNoZone
				}
				if sums[z] == nil {
					sums[z] = &sum{}
					order = append(order, z)
				}
				sums[z].add(r)
			}
		}
	}
	out := make([]*Node, 0, len(order))
	for _, z := range order {
		n := &Node{ID: "z:" + z, Kind: NodeZone, Label: z}
		sums[z].apply(n, currency, total)
		out = append(out, n)
	}
	sortNodes(out)
	return out
}

func categoriesOf(account *Node) []*Node {
	var out []*Node
	for _, c := range account.Children {
		if c.Kind == NodeCategory {
			out = append(out, c)
		}
	}
	return out
}

// kindOf is the kind id at the end of the id of a kind row ("a:x/c:compute/k:aws.ec2.instance").
func kindOf(id string) string {
	if i := strings.LastIndex(id, "/k:"); i >= 0 {
		return id[i+3:]
	}
	return id
}

// AddOverview fills in what the overview pages and the navigation of the page show and no row of the tree holds:
// Node.Zones of every account, and for all accounts together Tree.Groups (the categories with their kinds, a kind
// of several accounts joined by its id) and Tree.Zones. Build calls it; it is exported for a tree that was read
// from JSON without them. Amounts are added only where one currency holds them all: with one total per currency
// (Totals.ByCurrency), Groups carries counts and no amounts, and Tree.Zones is left out. An account that is shown
// in a currency of its own because it cannot be converted is in no sum over the accounts, as it is in no total.
func (t *Tree) AddOverview() {
	t.Groups, t.Zones = nil, nil
	single := len(t.Totals.ByCurrency) == 0
	currency, total := "", model.Micros(0)
	if single {
		currency, total = t.Currency, t.Totals.Monthly.Micro
	}
	type group struct {
		node  *Node
		sum   sum
		kinds map[string]*group
		order []string
	}
	cats := map[string]*group{}
	var all []*Node
	for _, a := range t.Accounts {
		cs := categoriesOf(a)
		if a.Monthly != nil {
			a.Zones = zonesOf(cs, a.Monthly.Currency, a.Monthly.Micro)
		}
		if single && (a.Monthly == nil || a.Monthly.Currency != currency) {
			continue // shown in a currency of its own: in no sum over the accounts
		}
		all = append(all, cs...)
		for _, c := range cs {
			cg := cats[c.Label]
			if cg == nil {
				cg = &group{node: &Node{ID: "all/c:" + strings.ToLower(c.Label), Kind: NodeCategory, Label: c.Label}, kinds: map[string]*group{}}
				cats[c.Label] = cg
			}
			cg.sum.add(c)
			for _, k := range c.Children {
				id := kindOf(k.ID)
				kg := cg.kinds[id]
				if kg == nil {
					kg = &group{node: &Node{ID: cg.node.ID + "/k:" + id, Kind: NodeKindGroup, Label: k.Label}}
					cg.kinds[id] = kg
					cg.order = append(cg.order, id)
				}
				kg.sum.add(k)
			}
		}
	}
	for _, c := range model.Categories {
		cg := cats[CategoryLabel(c)]
		if cg == nil {
			continue
		}
		cg.sum.apply(cg.node, currency, total)
		for _, id := range cg.order {
			kg := cg.kinds[id]
			kg.sum.apply(kg.node, currency, total)
			cg.node.Children = append(cg.node.Children, kg.node)
		}
		if single {
			sortNodes(cg.node.Children)
		} else {
			sort.SliceStable(cg.node.Children, func(i, j int) bool { return cg.node.Children[i].Label < cg.node.Children[j].Label })
		}
		t.Groups = append(t.Groups, cg.node)
	}
	if single {
		t.Zones = zonesOf(all, currency, total)
	}
}
