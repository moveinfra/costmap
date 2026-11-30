package fake

import (
	"encoding/json"
	"math"
	"strings"
	"time"

	"github.com/moveinfra/costmap/internal/model"
)

// EarlierNote is the note every made-up earlier scan carries.
const EarlierNote = "Demo data: this earlier scan is made up, like everything in the demo."

// earlierFormula replaces the formula of a cost line whose amount an earlier scan changed: the formula of the newer
// scan no longer holds, and the line says where its amount comes from.
const earlierFormula = "Demo data: made-up earlier amount"

// earlier lists the made-up earlier scans of a demo account: how many days before the scan they are derived from,
// the factor their measured usage has against it, and the factor of the size of the storage priced per GB (disks
// and buckets grow over time). The values are fixed, so the demo shows the same history every time.
var earlier = []struct {
	daysAgo int
	usage   float64
	size    float64
}{{35, 0.82, 0.70}, {28, 0.91, 0.78}, {21, 1.12, 0.86}, {14, 0.96, 0.93}, {7, 1.05, 0.97}}

// sized reports whether a cost line is priced by a stored size, which grows over time in the demo.
func sized(l *model.CostLine) bool {
	return l.Basis == model.BasisList && (l.Unit == "GB-month" || l.Unit == "GiB-month" || l.Unit == "GiB") &&
		!strings.HasPrefix(l.Component, "Instance hours")
}

// Earlier returns made-up earlier scans of a demo account, oldest first, derived from one scan of it: the same
// resources without those created after the earlier scan and without a fixed few that the two oldest scans lack,
// with less stored data and another amount of measured usage. "costmap demo" stores them so that the charts over
// time have something to show; each carries EarlierNote, and every line whose amount was changed says it is made
// up. The findings are left out; the caller annotates each scan as it does a real one.
func Earlier(scan *model.Scan) []*model.Scan {
	if scan == nil {
		return nil
	}
	raw, err := json.Marshal(scan)
	if err != nil {
		return nil
	}
	out := make([]*model.Scan, 0, len(earlier))
	for n, e := range earlier {
		var s model.Scan
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil
		}
		at := scan.Finished.Add(-time.Duration(e.daysAgo) * day)
		s.Started, s.Finished = at.Add(-scan.Finished.Sub(scan.Started)), at
		kept := s.Resources[:0]
		for i, r := range s.Resources {
			// Not there yet: created later, or one of the few resources the two oldest scans lack, so that an
			// account whose resources are all older still shows a change.
			if (r.Created != nil && r.Created.After(at)) || (i%9 == 4 && n < 2) {
				continue
			}
			r.Findings = nil
			for i := range r.Lines {
				l := &r.Lines[i]
				f := 1.0
				switch {
				case l.Basis == model.BasisUsage:
					f = e.usage
				case sized(l):
					f = e.size
				}
				if f == 1 || l.Amount == 0 || l.Quantity <= 0 {
					continue
				}
				q := l.Quantity * f
				if l.Basis != model.BasisUsage {
					q = math.Max(1, math.Round(q)) // a size is whole GB
				}
				// The quantity and the amount change together.
				l.Amount = model.Micros(math.Round(float64(l.Amount) * q / l.Quantity))
				l.Quantity = q
				l.Formula = earlierFormula
			}
			kept = append(kept, r)
		}
		s.Resources = kept
		s.Notes = append(s.Notes, EarlierNote)
		out = append(out, &s)
	}
	return out
}
