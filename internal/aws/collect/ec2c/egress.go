package ec2c

import (
	"context"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

const egressComponent = "Data transfer out (upper bound)"

const egressNote = "Upper bound, not part of any total. NetworkOut counts every byte the instance sent, including traffic that stays inside AWS " +
	"(same zone, other zones, other regions, other AWS services), which is free or cheaper than internet traffic. " +
	"The amount assumes all of it went to the internet at the highest list price tier. " +
	"The 100 GB of free internet transfer per month is per account and is not applied here."

// addEgress adds one upper-bound line per instance with measured outbound traffic: the traffic of the last 30 days
// priced as if all of it had left for the internet at the first paid tier. The real split by destination is not
// visible without flow logs or billing data, so the line is never summed (UpperBound).
func addEgress(ctx context.Context, e *collect.Env, rs []model.Resource) {
	var (
		asked bool
		got   priced
	)
	for i := range rs {
		r := &rs[i]
		if r.Kind != kindInstance || r.Usage == nil || r.Usage.NetOutGB == nil || !(*r.Usage.NetOutGB > 0) {
			continue
		}
		if !asked {
			asked = true
			got.p, got.err = lookup(ctx, e, price.QDataTransferOut(e.Region), "GB")
		}
		if got.err != nil {
			if r.Attrs == nil {
				r.Attrs = map[string]string{}
			}
			r.Attrs["data_transfer_out"] = "Not priced. " + collect.NotPriced("internet data transfer out of "+e.Region, got.err)
			continue
		}
		// Price everything at the most expensive tier: tiers are per account, and the bound must hold for any share.
		top := got.p
		top.USD = maxUSD(got.p)
		top.Tiers = nil
		line := collect.UsageLine(egressComponent, *r.Usage.NetOutGB, "GB", top, netLabel)
		line.UpperBound = true
		line.Note = egressNote
		r.Lines = append(r.Lines, line)
	}
}
