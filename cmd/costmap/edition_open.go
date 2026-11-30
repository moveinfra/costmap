//go:build !pro

package main

import "github.com/moveinfra/costmap/internal/edition"

// newEdition is the open edition: one connected cloud account, no AI advisor, no licence keys. The official build
// of CostMap Pro registers its own edition in its place; that code is not part of the open source tree.
func newEdition(edition.Options) edition.Edition { return edition.NewOpen() }

// demoExamples is the maker of the stored example answers of the AI review in "costmap export-demo". The open
// edition has no AI advisor, so the demo it writes shows the AI review as part of CostMap Pro.
func demoExamples() (examplesFunc, string) {
	return nil, "No example answers of the AI review: the AI advisor is not part of the open edition."
}
