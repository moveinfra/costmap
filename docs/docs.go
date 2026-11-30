// Package docs embeds documents that the program shows to the user.
package docs

import _ "embed"

// IAMPolicy is the minimal read-only AWS policy CostMap needs.
//
//go:embed iam-policy.json
var IAMPolicy string

// GCPPermissions is the read-only custom role for Google Cloud: the exact permissions CostMap uses, in the format of
// "gcloud iam roles create --file".
//
//go:embed gcp-permissions.json
var GCPPermissions string
