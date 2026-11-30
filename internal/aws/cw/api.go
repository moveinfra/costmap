// Package cw reads CloudWatch metrics with GetMetricStatistics only. GetMetricData is never used because it is always
// billed; GetMetricStatistics falls inside the free tier of 1,000,000 API requests a month. Every scan has a request
// budget so a large account cannot run up a bill. See docs/research/aws-inventory.md section 4.
package cw

import (
	"context"
	"errors"
	"time"
)

// Request is one GetMetricStatistics call.
type Request struct {
	Region     string
	Namespace  string            // e.g. "AWS/EC2"
	Metric     string            // e.g. "CPUUtilization"
	Dimensions map[string]string // e.g. {"InstanceId": "i-..."}
	Stats      []string          // any of "Average", "Maximum", "Minimum", "Sum", "SampleCount"
	Period     time.Duration     // e.g. time.Hour
	Start, End time.Time
	Unit       string // optional CloudWatch unit filter
}

// Point is one datapoint.
type Point struct {
	Time    time.Time
	Average float64
	Maximum float64
	Minimum float64
	Sum     float64
	Samples float64
}

// ErrBudget is returned when the scan's request budget is used up. Callers record a "skipped" gap and carry on.
var ErrBudget = errors.New("metric request budget exhausted")

// ErrDisabled is returned when metrics are switched off for this scan or this class of request.
var ErrDisabled = errors.New("metrics disabled")

// Class says why a metric is read: needed to price usage, or only for utilisation.
type Class int

const (
	ForCost        Class = iota // bucket sizes, NAT bytes, log bytes: read in modes "all" and "cost"
	ForUtilisation              // CPU, connections: read only in mode "all"
)

// Metrics reads datapoints. Implementations are safe for concurrent use and count requests against the budget.
type Metrics interface {
	Get(ctx context.Context, class Class, r Request) ([]Point, error)
	// Used returns how many requests this scan has sent so far and the budget.
	Used() (sent, budget int)
}
