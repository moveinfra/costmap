package render

import (
	"time"

	"github.com/moveinfra/costmap/internal/fake"
	"github.com/moveinfra/costmap/internal/findings"
	"github.com/moveinfra/costmap/internal/view"
	"github.com/moveinfra/costmap/internal/view/viewtest"
)

// demoNow is the clock of the demo data in these tests.
var demoNow = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

// demoTree is the tree of "costmap demo": the two made-up accounts with their findings.
func demoTree(currency string) *view.Tree {
	scans := fake.Scans(demoNow)
	for _, s := range scans {
		findings.Annotate(s, demoNow)
	}
	return view.Build(scans, view.Options{Currency: currency, Rates: viewtest.Rates})
}
