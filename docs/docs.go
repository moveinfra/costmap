// Package docs embeds documents that the program shows to the user.
package docs

import _ "embed"

// IAMPolicy is the minimal read-only AWS policy CostMap needs.
//
//go:embed iam-policy.json
var IAMPolicy string
