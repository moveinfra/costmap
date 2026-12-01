package ec2c

import (
	"context"
	"fmt"
	"strings"
	"testing"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

// kInstanceIn is kInstance in another region.
func kInstanceIn(region, itype string) string {
	return strings.Replace(kInstance(itype, "RunInstances", "Shared"), "|us-east-1|", "|"+region+"|", 1)
}

func sized(usd, vcpu, mem float64, itype string) price.Price {
	p := flatPrice(usd, "Hrs", "SKU-"+itype, "BoxUsage:"+itype)
	p.VCPU, p.MemoryGiB = vcpu, mem
	return p
}

func altPrices() *fakePricer {
	pr := listPrices()
	pr.prices[kInstance("m5.large", "RunInstances", "Shared")] = sized(0.096, 2, 8, "m5.large")
	pr.prices[kInstanceIn("eu-central-1", "m5.large")] = sized(0.115, 2, 8, "m5.large")
	pr.prices[kInstanceIn("eu-north-1", "m5.large")] = sized(0.102, 2, 8, "m5.large")
	// eu-west-1, eu-south-1 and us-west-2 have no price here: left out.
	pr.prices[kInstance("m5.xlarge", "RunInstances", "Shared")] = sized(0.192, 4, 16, "m5.xlarge")
	// No m5.medium, m5.small: no smaller row (two steps at most).
	pr.prices[kInstance("m7i.large", "RunInstances", "Shared")] = sized(0.1008, 2, 8, "m7i.large")
	pr.prices[kInstance("m7g.large", "RunInstances", "Shared")] = sized(0.0816, 2, 8, "m7g.large")
	return pr
}

func TestInstanceAlternatives(t *testing.T) {
	pr := altPrices()
	e, gaps := testEnv(t, &fakeEC2{instances: onePage(inst("i-1", "m5.large", "running"))}, pr, nil)
	rs, err := runInstances(context.Background(), e)
	if err != nil || len(rs) != 1 {
		t.Fatalf("rs=%d err=%v", len(rs), err)
	}
	r := rs[0]
	var got []string
	for _, a := range r.Alternatives {
		got = append(got, fmt.Sprintf("%s|%s|%s|%d|%s|%v|%v/%v|%s", a.Group, a.Label, a.Region, a.Monthly, a.Currency, a.Current, a.VCPU, a.MemoryGiB, a.Note))
	}
	want := []string{
		"region|m5.large|us-east-1|70080000|USD|true|2/8|",
		"region|m5.large|eu-central-1|83950000|USD|false|2/8|",
		"region|m5.large|eu-north-1|74460000|USD|false|2/8|",
		"size|m5.xlarge|us-east-1|140160000|USD|false|4/16|",
		"family|m7i.large|us-east-1|73584000|USD|false|2/8|",
		"family|m7g.large|us-east-1|59568000|USD|false|2/8|" + noteGraviton,
		"eu-cloud|UpCloud PREMIUM-2xCPU-8GB|Frankfurt|38000000|EUR|false|2/8|nearest size, list price",
		"eu-cloud|Hetzner CCX13|Falkenstein|42990000|EUR|false|2/8|nearest size, list price",
		"eu-cloud|Scaleway PRO2-XXS|Paris|40950000|EUR|false|2/8|nearest size, list price",
		"eu-cloud|OVHcloud b3-8|Europe|37380000|EUR|false|2/8|nearest size, list price",
		"eu-cloud|Exoscale standard.large|Frankfurt|68130000|EUR|false|2/8|nearest size, list price",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("alternatives:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// The current row is the instance-hours line.
	if r.Alternatives[0].Monthly != r.Lines[0].Amount || r.Alternatives[0].Source != r.Lines[0].Source || r.Alternatives[0].PriceDate != r.Lines[0].PriceDate {
		t.Errorf("current row %+v differs from the line %+v", r.Alternatives[0], r.Lines[0])
	}
	if r.Attrs["vcpu"] != "2" || r.Attrs["memory_gib"] != "8" {
		t.Errorf("attrs = %v", r.Attrs)
	}
	for _, a := range r.Alternatives {
		if a.Monthly <= 0 {
			t.Errorf("a zero row: %+v", a)
		}
	}
	if len(*gaps) != 0 {
		t.Errorf("a missing alternative price became a gap: %+v", *gaps)
	}
	// m5.medium and m5.small were tried for the smaller size, no further step.
	if pr.count(kInstance("m5.medium", "RunInstances", "Shared")) != 1 || pr.count(kInstance("m5.small", "RunInstances", "Shared")) != 1 ||
		pr.count(kInstance("m5.micro", "RunInstances", "Shared")) != 0 {
		t.Errorf("size steps asked: %v", pr.asked)
	}
}

// Instances that are not running at an on-demand list price get no alternatives, and nothing is asked for them.
func TestInstanceAlternativesOnlyForPricedOnDemand(t *testing.T) {
	for name, in := range map[string]types.Instance{
		"stopped":   inst("i-1", "m5.large", "stopped"),
		"spot":      inst("i-1", "m5.large", "running", func(i *types.Instance) { i.InstanceLifecycle = types.InstanceLifecycleTypeSpot }),
		"dedicated": inst("i-1", "m5.large", "running", func(i *types.Instance) { i.Placement.Tenancy = types.TenancyDedicated }),
		"no price":  inst("i-1", "x9.mega", "running"),
	} {
		pr := altPrices()
		e, _ := testEnv(t, &fakeEC2{instances: onePage(in)}, pr, nil)
		rs, _ := runInstances(context.Background(), e)
		if len(rs) != 1 || len(rs[0].Alternatives) != 0 {
			t.Errorf("%s: alternatives = %+v", name, rs[0].Alternatives)
		}
		if len(pr.asked) > 1 {
			t.Errorf("%s: asked %v", name, pr.asked)
		}
	}
}

// Windows has no Graviton price: the row is left out, the others stay.
func TestInstanceAlternativesWindows(t *testing.T) {
	pr := altPrices()
	pr.prices[kInstance("m5.large", "RunInstances:0002", "Shared")] = sized(0.188, 2, 8, "m5.large")
	pr.prices[kInstance("m7i.large", "RunInstances:0002", "Shared")] = sized(0.1928, 2, 8, "m7i.large")
	e, _ := testEnv(t, &fakeEC2{instances: onePage(inst("i-1", "m5.large", "running", func(i *types.Instance) {
		i.UsageOperation = awssdk.String("RunInstances:0002")
	}))}, pr, nil)
	rs, _ := runInstances(context.Background(), e)
	var labels []string
	for _, a := range rs[0].Alternatives {
		if a.Group != model.AltEUCloud {
			labels = append(labels, a.Label)
		}
	}
	if strings.Join(labels, ",") != "m5.large,m7i.large" {
		t.Errorf("rows = %v", labels)
	}
}

// Only maxAltTypes distinct types get the rows that need lookups; the others keep the current and EU rows.
func TestInstanceAlternativesBound(t *testing.T) {
	pr := altPrices()
	var ins []types.Instance
	for i := 0; i < maxAltTypes+2; i++ {
		itype := fmt.Sprintf("m5.t%d", i)
		pr.prices[kInstance(itype, "RunInstances", "Shared")] = sized(0.1, 2, 8, itype)
		ins = append(ins, inst(fmt.Sprintf("i-%d", i), itype, "running"))
		ins = append(ins, inst(fmt.Sprintf("i-%db", i), itype, "running")) // a twin: same key, no extra lookups
	}
	e, _ := testEnv(t, &fakeEC2{instances: onePage(ins...)}, pr, nil)
	rs, _ := runInstances(context.Background(), e)
	types := map[string]bool{}
	for _, k := range pr.asked {
		types[k] = true
	}
	// One own lookup per type, plus 5 other regions and 2 families per type that gets alternatives (its size is not on the ladder).
	if want := (maxAltTypes + 2) + maxAltTypes*7; len(pr.asked) != want || len(types) != want {
		t.Errorf("%d lookups (%d distinct), want %d", len(pr.asked), len(types), want)
	}
	for _, r := range rs {
		if len(r.Alternatives) != 6 || !r.Alternatives[0].Current {
			t.Errorf("%s: %d rows, want the current row and 5 EU rows", r.ShortID, len(r.Alternatives))
		}
	}
}
