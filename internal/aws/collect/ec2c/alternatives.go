package ec2c

import (
	"context"
	"regexp"
	"strconv"
	"strings"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/euprices"
	"github.com/moveinfra/costmap/internal/model"
)

// altRegions are the regions every priced instance type is compared in, besides its own.
var altRegions = []string{"eu-central-1", "eu-west-1", "eu-north-1", "eu-south-1", "us-east-1", "us-west-2"}

// sizeLadder is the order of EC2 instance sizes. A family has only some of them; a size without a price is
// skipped, at most maxSizeSteps steps away from the size of the instance.
var sizeLadder = []string{"nano", "micro", "small", "medium", "large", "xlarge", "2xlarge", "3xlarge", "4xlarge",
	"6xlarge", "8xlarge", "9xlarge", "10xlarge", "12xlarge", "16xlarge", "18xlarge", "24xlarge", "32xlarge", "48xlarge"}

const maxSizeSteps = 2

// maxAltTypes bounds the price lookups of one region run: only the first maxAltTypes distinct pairs of instance type
// and usage operation get the rows that need further lookups (other regions, sizes, families). Every other priced
// instance gets its current row and the EU-cloud rows, which need no lookup. Each further pair costs at most
// 6 + 2 x maxSizeSteps + 2 = 12 lookups, all cached like every other price.
const maxAltTypes = 8

// familyTargets maps the class letter of a general-purpose, compute or memory family to a current-generation x86
// family and to the Graviton (Arm) family of the same class.
var familyTargets = map[string][2]string{
	"m": {"m7i", "m7g"},
	"c": {"c7i", "c7g"},
	"r": {"r7i", "r7g"},
	"t": {"t3", "t4g"},
}

var familyShape = regexp.MustCompile(`^([a-z])[0-9]+[a-z-]*$`)

// noteGraviton is the caveat of a row in an Arm family.
const noteGraviton = "Arm (Graviton): needs arm64 builds"

// alternatives fills Resource.Alternatives of every running, priced on-demand instance with shared tenancy: the
// current option, the same type in altRegions, one smaller and one larger size, the same size in a current x86 and in
// the Graviton family, and the nearest server of the EU-owned clouds (internal/euprices). A price that cannot be
// found is left out; nothing here becomes a gap or a zero. memo holds the price lookups of the instances themselves.
func addAlternatives(ctx context.Context, e *collect.Env, rs []model.Resource, memo map[string]priced) {
	alt := &altFinder{ctx: ctx, e: e, memo: map[string]priced{}}
	given := map[string]bool{}
	for i := range rs {
		r := &rs[i]
		if r.Kind != kindInstance || r.State != "running" || r.NotPricedReason != "" || r.Attrs["tenancy"] != "default" ||
			r.Attrs["lifecycle"] != "on-demand" || len(r.Lines) == 0 || r.Lines[0].Component != "Instance hours" ||
			r.Lines[0].Basis != model.BasisList {
			continue
		}
		op := r.Attrs["usage_operation"]
		if op == "RunInstances:00g0" {
			op = "RunInstances"
		}
		own, ok := memo[r.Type+"|"+op+"|Shared"]
		if !ok || own.err != nil {
			continue
		}
		if own.p.VCPU > 0 {
			r.Attrs["vcpu"] = strconv.FormatFloat(own.p.VCPU, 'f', -1, 64)
		}
		if own.p.MemoryGiB > 0 {
			r.Attrs["memory_gib"] = strconv.FormatFloat(own.p.MemoryGiB, 'f', -1, 64)
		}
		list := []model.Alternative{row(r.Type, e.Region, own.p, model.AltRegion, "")}
		list[0].Current = true
		key := r.Type + "|" + op
		if !given[key] && len(given) >= maxAltTypes {
			r.Alternatives = append(list, euprices.Nearest(own.p.VCPU, own.p.MemoryGiB)...)
			continue
		}
		given[key] = true
		for _, region := range altRegions {
			if region == e.Region {
				continue
			}
			if p, ok := alt.find(region, r.Type, op); ok {
				list = append(list, row(r.Type, region, p, model.AltRegion, ""))
			}
		}
		family, size, _ := strings.Cut(r.Type, ".")
		if at := ladderIndex(size); at >= 0 {
			for _, dir := range []int{-1, 1} {
				for step := 1; step <= maxSizeSteps; step++ {
					j := at + dir*step
					if j < 0 || j >= len(sizeLadder) {
						break
					}
					t := family + "." + sizeLadder[j]
					if p, ok := alt.find(e.Region, t, op); ok {
						list = append(list, row(t, e.Region, p, model.AltSize, ""))
						break
					}
				}
			}
		}
		if m := familyShape.FindStringSubmatch(family); m != nil && size != "" {
			for i, target := range familyTargets[m[1]] {
				if target == "" || target == family {
					continue
				}
				t := target + "." + size
				if p, ok := alt.find(e.Region, t, op); ok {
					note := ""
					if i == 1 {
						note = noteGraviton
					}
					list = append(list, row(t, e.Region, p, model.AltFamily, note))
				}
			}
		}
		r.Alternatives = append(list, euprices.Nearest(own.p.VCPU, own.p.MemoryGiB)...)
	}
}

// altFinder looks up the prices of the alternatives, each once per region run.
type altFinder struct {
	ctx  context.Context
	e    *collect.Env
	memo map[string]priced
}

func (a *altFinder) find(region, itype, op string) (price.Price, bool) {
	key := region + "|" + itype + "|" + op
	got, ok := a.memo[key]
	if !ok {
		got.p, got.err = lookup(a.ctx, a.e, price.QEC2Instance(region, itype, op, "Shared"), "Hrs")
		if got.err == nil && !flat(got.p) {
			got.err = price.ErrAmbiguous
		}
		a.memo[key] = got
	}
	return got.p, got.err == nil
}

// row is one alternative at an hourly price for a month of price.HoursPerMonth.
func row(itype, region string, p price.Price, group, note string) model.Alternative {
	date := p.Published
	if date == "" {
		date = p.Effective
	}
	return model.Alternative{
		Label: itype, Provider: "aws", Region: region, Type: itype, VCPU: p.VCPU, MemoryGiB: p.MemoryGiB,
		Monthly: model.FromFloat(p.USD * price.HoursPerMonth), Currency: "USD", Group: group,
		Source: p.Source(), PriceDate: date, Note: note,
	}
}

func ladderIndex(size string) int {
	for i, s := range sizeLadder {
		if s == size {
			return i
		}
	}
	return -1
}
