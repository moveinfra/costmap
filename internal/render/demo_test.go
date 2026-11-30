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

// demoTree is the tree of "costmap demo": the AWS and UpCloud accounts of the demo with their findings.
func demoTree(currency string) *view.Tree {
	// The layout tests and the golden files were made with the AWS and UpCloud accounts of the demo; the Google
	// Cloud account (USD, like AWS) adds rows but no layout case of its own, so it is left out here.
	scans := fake.Scans(demoNow)[:2]
	for _, s := range scans {
		findings.Annotate(s, demoNow)
	}
	return view.Build(scans, view.Options{Currency: currency, Rates: viewtest.Rates})
}
