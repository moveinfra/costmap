package fake

import (
	"strconv"
	"strings"

	"github.com/moveinfra/costmap/internal/euprices"
	"github.com/moveinfra/costmap/internal/model"
)

// The options near each running on-demand EC2 instance and each UpCloud server of the sample (Resource.Alternatives),
// built by the rules of the real providers (internal/aws/collect/ec2c, internal/upcloud): the current option, the
// same type in other regions or zones, one smaller and one larger size, another family, and the nearest server of the
// EU-owned clouds (internal/euprices). Every amount is an hourly list price x the hours of the month.

// AltPriceDate is the day the EC2 prices of ec2Alt were read from the AWS Price List API (Linux, shared tenancy,
// on demand; publication date of the price list 2026-11-24).
const AltPriceDate = "2026-11-30"

type ec2Price struct {
	vcpu, memGiB float64
	perHour      map[string]float64 // USD per hour by region
}

// ec2Alt holds the EC2 list prices the alternatives of the sample need. A type that is missing in a region (m7g in
// eu-south-1) is not offered there, as the price list says.
var ec2Alt = map[string]ec2Price{
	"m5.2xlarge":  {vcpu: 8, memGiB: 32, perHour: map[string]float64{"eu-central-1": 0.46, "eu-west-1": 0.428, "eu-north-1": 0.408, "eu-south-1": 0.448, "us-east-1": 0.384, "us-west-2": 0.384}},
	"m5.4xlarge":  {vcpu: 16, memGiB: 64, perHour: map[string]float64{"eu-central-1": 0.92, "eu-west-1": 0.856, "eu-north-1": 0.816, "eu-south-1": 0.896, "us-east-1": 0.768, "us-west-2": 0.768}},
	"m5.large":    {vcpu: 2, memGiB: 8, perHour: map[string]float64{"eu-central-1": 0.115, "eu-west-1": 0.107, "eu-north-1": 0.102, "eu-south-1": 0.112, "us-east-1": 0.096, "us-west-2": 0.096}},
	"m5.xlarge":   {vcpu: 4, memGiB: 16, perHour: map[string]float64{"eu-central-1": 0.23, "eu-west-1": 0.214, "eu-north-1": 0.204, "eu-south-1": 0.224, "us-east-1": 0.192, "us-west-2": 0.192}},
	"m7g.2xlarge": {vcpu: 8, memGiB: 32, perHour: map[string]float64{"eu-central-1": 0.391, "eu-west-1": 0.3638, "eu-north-1": 0.3468, "us-east-1": 0.3264, "us-west-2": 0.3264}},
	"m7g.large":   {vcpu: 2, memGiB: 8, perHour: map[string]float64{"eu-central-1": 0.0978, "eu-west-1": 0.091, "eu-north-1": 0.0867, "us-east-1": 0.0816, "us-west-2": 0.0816}},
	"m7g.xlarge":  {vcpu: 4, memGiB: 16, perHour: map[string]float64{"eu-central-1": 0.1955, "eu-west-1": 0.1819, "eu-north-1": 0.1734, "us-east-1": 0.1632, "us-west-2": 0.1632}},
	"m7i.2xlarge": {vcpu: 8, memGiB: 32, perHour: map[string]float64{"eu-central-1": 0.483, "eu-west-1": 0.4494, "eu-north-1": 0.4284, "eu-south-1": 0.4704, "us-east-1": 0.4032, "us-west-2": 0.4032}},
	"m7i.large":   {vcpu: 2, memGiB: 8, perHour: map[string]float64{"eu-central-1": 0.12075, "eu-west-1": 0.11235, "eu-north-1": 0.1071, "eu-south-1": 0.1176, "us-east-1": 0.1008, "us-west-2": 0.1008}},
	"m7i.xlarge":  {vcpu: 4, memGiB: 16, perHour: map[string]float64{"eu-central-1": 0.2415, "eu-west-1": 0.2247, "eu-north-1": 0.2142, "eu-south-1": 0.2352, "us-east-1": 0.2016, "us-west-2": 0.2016}},
	"t3.medium":   {vcpu: 2, memGiB: 4, perHour: map[string]float64{"eu-central-1": 0.048, "eu-west-1": 0.0456, "eu-north-1": 0.0432, "eu-south-1": 0.0479, "us-east-1": 0.0416, "us-west-2": 0.0416}},
	"t3.micro":    {vcpu: 2, memGiB: 1, perHour: map[string]float64{"eu-central-1": 0.012, "eu-west-1": 0.0114, "eu-north-1": 0.0108, "eu-south-1": 0.012, "us-east-1": 0.0104, "us-west-2": 0.0104}},
	"t4g.large":   {vcpu: 2, memGiB: 8, perHour: map[string]float64{"eu-central-1": 0.0768, "eu-west-1": 0.0736, "eu-north-1": 0.0688, "eu-south-1": 0.0768, "us-east-1": 0.0672, "us-west-2": 0.0672}},
	"t4g.medium":  {vcpu: 2, memGiB: 4, perHour: map[string]float64{"eu-central-1": 0.0384, "eu-west-1": 0.0368, "eu-north-1": 0.0344, "eu-south-1": 0.0384, "us-east-1": 0.0336, "us-west-2": 0.0336}},
	"t4g.micro":   {vcpu: 2, memGiB: 1, perHour: map[string]float64{"eu-central-1": 0.0096, "eu-west-1": 0.0092, "eu-north-1": 0.0086, "eu-south-1": 0.0096, "us-east-1": 0.0084, "us-west-2": 0.0084}},
	"t4g.nano":    {vcpu: 2, memGiB: 0.5, perHour: map[string]float64{"eu-central-1": 0.0048, "eu-west-1": 0.0046, "eu-north-1": 0.0043, "eu-south-1": 0.0048, "us-east-1": 0.0042, "us-west-2": 0.0042}},
	"t4g.small":   {vcpu: 2, memGiB: 2, perHour: map[string]float64{"eu-central-1": 0.0192, "eu-west-1": 0.0184, "eu-north-1": 0.0172, "eu-south-1": 0.0192, "us-east-1": 0.0168, "us-west-2": 0.0168}},
}

// The tables of the real collector.
var (
	altRegions   = []string{"eu-central-1", "eu-west-1", "eu-north-1", "eu-south-1", "us-east-1", "us-west-2"}
	altSizes     = []string{"nano", "micro", "small", "medium", "large", "xlarge", "2xlarge", "3xlarge", "4xlarge", "6xlarge", "8xlarge", "9xlarge", "10xlarge", "12xlarge", "16xlarge", "18xlarge", "24xlarge", "32xlarge", "48xlarge"}
	altFamilies  = map[string][2]string{"m": {"m7i", "m7g"}, "c": {"c7i", "c7g"}, "r": {"r7i", "r7g"}, "t": {"t3", "t4g"}}
	altGraviton  = "Arm (Graviton): needs arm64 builds"
	altSizeSteps = 2
)

func ec2Row(itype, region, group, note string) (model.Alternative, bool) {
	p, ok := ec2Alt[itype]
	h, ok2 := p.perHour[region]
	if !ok || !ok2 {
		return model.Alternative{}, false
	}
	return model.Alternative{
		Label: itype, Provider: "aws", Region: region, Type: itype, VCPU: p.vcpu, MemoryGiB: p.memGiB,
		Monthly: model.FromFloat(h * awsHours), Currency: "USD", Group: group,
		Source:    "Demo data. AWS list price read on " + AltPriceDate + ": EC2 " + itype + ", Linux, shared tenancy, on demand, " + region + ".",
		PriceDate: AltPriceDate, Note: note,
	}, true
}

// ec2Alternatives returns the alternatives of an instance whose instance-hours line is line, and sets its vcpu and
// memory attributes.
func ec2Alternatives(r *model.Resource, line model.CostLine) []model.Alternative {
	cur, ok := ec2Row(r.Type, r.Region, model.AltRegion, "")
	if !ok {
		return nil
	}
	// The current option is the instance itself: its own line, as the real collector takes its own price.
	cur.Current, cur.Monthly, cur.Source, cur.PriceDate = true, line.Amount, line.Source, line.PriceDate
	r.Attrs["vcpu"] = strconv.FormatFloat(cur.VCPU, 'f', -1, 64)
	r.Attrs["memory_gib"] = strconv.FormatFloat(cur.MemoryGiB, 'f', -1, 64)
	list := []model.Alternative{cur}
	for _, region := range altRegions {
		if region == r.Region {
			continue
		}
		if a, ok := ec2Row(r.Type, region, model.AltRegion, ""); ok {
			list = append(list, a)
		}
	}
	family, size, _ := strings.Cut(r.Type, ".")
	at := -1
	for i, s := range altSizes {
		if s == size {
			at = i
		}
	}
	if at >= 0 {
		for _, dir := range []int{-1, 1} {
			for step := 1; step <= altSizeSteps; step++ {
				j := at + dir*step
				if j < 0 || j >= len(altSizes) {
					break
				}
				if a, ok := ec2Row(family+"."+altSizes[j], r.Region, model.AltSize, ""); ok {
					list = append(list, a)
					break
				}
			}
		}
	}
	for i, target := range altFamilies[family[:1]] {
		if target == family {
			continue
		}
		note := ""
		if i == 1 {
			note = altGraviton
		}
		if a, ok := ec2Row(target+"."+size, r.Region, model.AltFamily, note); ok {
			list = append(list, a)
		}
	}
	return append(list, euprices.Nearest(cur.VCPU, cur.MemoryGiB)...)
}

// UpCloud plans of one core and 1 GB that UpCloud offers now, with their prices in EUR per hour (the same in fi-hel1
// and de-fra1; internal/upcloud/testdata). The sample's own plan 1xCPU-1GB is no longer offered, so it has no
// neighbouring sizes in its own family.
var upAltPlans = []struct {
	name, family string
	perHour      float64
}{
	{"PREMIUM-1xCPU-1GB", "Premium", 0.00744},
	{"STARTER-1xCPU-1GB", "Starter", 0.004464},
}

func upZoneSource(key, zone string) string {
	return "Demo data. UpCloud price list entry " + key + ", zone " + zone + ", read on " + PriceDate + "."
}

// upAlternatives returns the alternatives of a server on the plan 1xCPU-1GB whose plan line is line.
func upAlternatives(zone string, line model.CostLine) []model.Alternative {
	key := "server_plan_" + upPlan
	row := func(label, z string, perHour float64, group, source, note string) model.Alternative {
		return model.Alternative{Label: label, Provider: "upcloud", Region: z, Type: label, VCPU: 1, MemoryGiB: 1,
			Monthly: model.FromFloat(perHour * upHoursCapped), Currency: "EUR", Group: group, Source: source,
			PriceDate: PriceDate, Note: note}
	}
	cur := row(upPlan, zone, 0, model.AltRegion, line.Source, "")
	cur.Current, cur.Monthly = true, line.Amount
	list := []model.Alternative{cur}
	for _, z := range []struct {
		zone string
		rate float64
	}{{upFra, upPlanFra}, {upHel, upPlanHel}} {
		if z.zone != zone {
			list = append(list, row(upPlan, z.zone, z.rate, model.AltRegion, upZoneSource(key, z.zone), ""))
		}
	}
	for _, p := range upAltPlans {
		list = append(list, row(p.name, zone, p.perHour, model.AltFamily, upZoneSource("server_plan_"+p.name, zone), p.family))
	}
	return append(list, euprices.Nearest(1, 1, "upcloud")...)
}
