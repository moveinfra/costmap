package view

import (
	"sort"
	"time"

	"github.com/moveinfra/costmap/internal/model"
)

// HistoryPoint is what one stored scan says about a resource or about its whole account.
type HistoryPoint struct {
	Time string `json:"time"` // RFC 3339, when the scan finished
	// Monthly is the estimate in that scan, as the tree of that scan alone would show it. Nil when the resource was
	// not in the scan (Present is false), had no price in it, or was in a currency that History.Currency cannot
	// stand for.
	Monthly *Money `json:"monthly,omitempty"`
	// UpTo is the sum of the upper bounds in that scan. It is in no total, as everywhere.
	UpTo *Money `json:"up_to,omitempty"`
	// Present is false when the scan did not hold the resource. Always true in the history of an account.
	Present bool `json:"present"`
	// AtLeast and Resources are set in the history of an account: the total of that scan was a lower bound, and
	// the number of resources it held.
	AtLeast   bool `json:"at_least,omitempty"`
	Resources int  `json:"resources,omitempty"`
}

// History is the estimate of one resource, or of one account, in each stored scan, oldest first (GET /api/history).
// Every point is computed from its own scan by the code that builds the tree and the detail; all are converted with
// the rate in use now, so a change between two points is a change of the estimate and never of the rate.
type History struct {
	// Currency is the currency the account is shown in now; every amount of Points is in it.
	Currency string         `json:"currency"`
	Points   []HistoryPoint `json:"points"`
}

func scanTime(s *model.Scan) time.Time {
	if s.Finished.IsZero() {
		return s.Started
	}
	return s.Finished
}

// BuildHistory returns the history of the resource with the given id over the scans of one account, or of the
// account itself when resourceID is empty. The scans may come in any order; nil scans are skipped.
func BuildHistory(scans []*model.Scan, resourceID string, opt Options) History {
	list := make([]*model.Scan, 0, len(scans))
	for _, s := range scans {
		if s != nil {
			list = append(list, s)
		}
	}
	sort.SliceStable(list, func(i, j int) bool { return scanTime(list[i]).Before(scanTime(list[j])) })
	h := History{Points: []HistoryPoint{}}
	if len(list) == 0 {
		return h
	}
	opt.Account = ""
	one := func(s *model.Scan) []*model.Scan { return []*model.Scan{s} }
	h.Currency = Build(one(list[len(list)-1]), opt).Accounts[0].Monthly.Currency
	keep := func(m *Money) *Money {
		if m == nil || m.Currency != h.Currency {
			return nil
		}
		c := *m
		return &c
	}
	for _, s := range list {
		p := HistoryPoint{Time: scanTime(s).UTC().Format(time.RFC3339)}
		if resourceID == "" {
			t := Build(one(s), opt)
			n := t.Accounts[0]
			p.Present = true
			p.Monthly, p.UpTo = keep(n.Monthly), keep(n.UpTo)
			p.AtLeast = n.AtLeast
			p.Resources = len(s.Resources)
		} else if d, ok := BuildDetail(one(s), resourceID, opt); ok {
			p.Present = true
			p.Monthly, p.UpTo = keep(d.Monthly), keep(d.UpTo)
		}
		h.Points = append(h.Points, p)
	}
	return h
}
