// Package collect is the contract between the AWS provider (internal/aws) and its service collectors, which live in
// the sub-packages ec2c, netc, datac and miscc. Each collector registers itself with Register from an init function.
// Collectors only call List/Describe/Get APIs named in docs/iam-policy.json. They drop sensitive fields (Lambda
// environment, VPN gateway configuration, CloudFront origins, all tags except Name and grouping tags) before returning.
package collect

import (
	"context"
	"sort"
	"sync"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"

	"github.com/moveinfra/costmap/internal/aws/cw"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
)

// Env is what a collector gets for one region (or once, with Region "global", for global services).
type Env struct {
	Cfg       awssdk.Config // already set to Region; for global collectors set to us-east-1
	Region    string        // region code, or "global"
	AccountID string        // 12-digit AWS account id
	Partition string        // "aws"
	Price     price.Pricer
	Metrics   cw.Metrics
	Opt       provider.Options
	Now       func() (now nowTime) // injected clock, see clock.go
	// Gap records something this collector could not see without failing the whole collector.
	Gap func(g model.Gap)
}

// Collector lists and prices the resources of one AWS service.
type Collector struct {
	Name   string // short id used in progress and gaps, e.g. "ec2", "rds"
	Global bool   // true for services that are not regional (S3 bucket list, Route 53, CloudFront, IAM)
	// Run returns the resources it found. An access-denied or other API error is returned as error and becomes a Gap for
	// "<region> / <Name>"; the scan carries on with other collectors.
	Run func(ctx context.Context, e *Env) ([]model.Resource, error)
}

var (
	regMu      sync.Mutex
	collectors []Collector
)

// Register adds a collector. Call it from an init function in the collector's file.
func Register(c Collector) {
	regMu.Lock()
	defer regMu.Unlock()
	collectors = append(collectors, c)
}

// Collectors returns the registered collectors sorted by name.
func Collectors() []Collector {
	regMu.Lock()
	defer regMu.Unlock()
	out := append([]Collector(nil), collectors...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
