package ec2c

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/cw"
	"github.com/moveinfra/costmap/internal/model"
)

const (
	cpuWindow = 14 * 24 * time.Hour // utilisation window, hourly points (336 at most)
	netWindow = 30 * 24 * time.Hour // traffic window, daily sums
	netLabel  = "last 30 days"
	// bytesPerGB is decimal on purpose. Whether AWS meters transfer in 10^9 or 2^30 bytes is not verified; the
	// decimal figure is the larger one, so an "up to" amount derived from it cannot understate.
	bytesPerGB    = 1e9
	usageWorkers  = 8
	usageMaxFails = 3 // after this many failed metric requests the collector stops asking
)

// usageState is shared by the workers of one run.
type usageState struct {
	mu       sync.Mutex
	stop     bool // no further requests: disabled, budget used up or too many failures
	budget   bool
	fails    int
	firstErr error
	skipped  int // instances not (fully) measured because of the budget or failures
}

func (s *usageState) stopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stop
}

// note records the outcome of one request and reports whether it produced data.
func (s *usageState) note(err error) bool {
	if err == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case errors.Is(err, cw.ErrDisabled):
		s.stop = true
	case errors.Is(err, cw.ErrBudget):
		s.stop, s.budget = true, true
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		s.stop = true
	default:
		s.fails++
		if s.firstErr == nil {
			s.firstErr = err
		}
		if s.fails >= usageMaxFails {
			s.stop = true
		}
	}
	return false
}

// addUsage reads CloudWatch utilisation for the running instances in rs. Instances in other states are skipped: they
// publish no datapoints now and each one would cost three requests of the scan's budget.
func addUsage(ctx context.Context, e *collect.Env, rs []model.Resource) {
	if e.Metrics == nil || e.Now == nil {
		return
	}
	end := e.Now().UTC().Truncate(time.Hour)
	var idx []int
	for i := range rs {
		if rs[i].Kind == kindInstance && rs[i].State == "running" {
			idx = append(idx, i)
		}
	}
	if len(idx) == 0 {
		return
	}
	st := &usageState{}
	jobs := make(chan int)
	var wg sync.WaitGroup
	workers := usageWorkers
	if len(idx) < workers {
		workers = len(idx)
	}
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				// Each worker writes only its own element of rs.
				u, complete := instanceUsage(ctx, e, st, rs[i].ShortID, end)
				rs[i].Usage = u
				if !complete {
					st.mu.Lock()
					st.skipped++
					st.mu.Unlock()
				}
			}
		}()
	}
	for _, i := range idx {
		jobs <- i
	}
	close(jobs)
	wg.Wait()

	if e.Gap == nil {
		return
	}
	scope := e.Region + " / ec2 metrics"
	switch {
	case st.budget:
		e.Gap(model.Gap{Scope: scope, Status: model.GapSkipped, Message: fmt.Sprintf(
			"The metric request budget of this scan was used up; utilisation and traffic are missing or incomplete for %d of %d running instances.", st.skipped, len(idx))})
	case st.fails > 0:
		e.Gap(model.Gap{Scope: scope, Status: model.GapPartial, Message: fmt.Sprintf(
			"CloudWatch metrics could not be read (%s); utilisation and traffic are missing or incomplete for %d of %d running instances.", safeErr(st.firstErr), st.skipped, len(idx))})
	}
}

// instanceUsage sends up to three requests for one instance. complete is false when a request was not sent or failed
// for a reason other than metrics being switched off.
func instanceUsage(ctx context.Context, e *collect.Env, st *usageState, instanceID string, end time.Time) (u *model.Usage, complete bool) {
	dims := map[string]string{"InstanceId": instanceID}
	usage := &model.Usage{}
	have := false
	complete = true

	get := func(metric string, stats []string, period, window time.Duration) ([]cw.Point, bool) {
		if st.stopped() {
			st.mu.Lock()
			disabledOnly := !st.budget && st.fails == 0
			st.mu.Unlock()
			if !disabledOnly {
				complete = false
			}
			return nil, false
		}
		pts, err := e.Metrics.Get(ctx, cw.ForUtilisation, cw.Request{
			Region: e.Region, Namespace: "AWS/EC2", Metric: metric, Dimensions: dims,
			Stats: stats, Period: period, Start: end.Add(-window), End: end,
		})
		if !st.note(err) {
			if !errors.Is(err, cw.ErrDisabled) {
				complete = false
			}
			return nil, false
		}
		return pts, true
	}

	if pts, ok := get("CPUUtilization", []string{"Average", "Maximum"}, time.Hour, cpuWindow); ok && len(pts) > 0 {
		avg, max, p995, days := cpuStats(pts, end.Add(-cpuWindow))
		usage.CPUAvg, usage.CPUMax, usage.CPUP99, usage.Days = &avg, &max, &p995, days
		have = true
	}
	if pts, ok := get("NetworkOut", []string{"Sum"}, 24*time.Hour, netWindow); ok && len(pts) > 0 {
		gb := sumOf(pts) / bytesPerGB
		usage.NetOutGB = &gb
		usage.Extra = map[string]float64{"net_days": float64(len(pts))}
		have = true
	}
	if pts, ok := get("NetworkIn", []string{"Sum"}, 24*time.Hour, netWindow); ok && len(pts) > 0 {
		gb := sumOf(pts) / bytesPerGB
		usage.NetInGB = &gb
		if usage.Extra == nil {
			usage.Extra = map[string]float64{"net_days": float64(len(pts))}
		}
		have = true
	}
	if !have {
		return nil, complete
	}
	return usage, complete
}

// cpuStats reduces hourly datapoints to the mean of the hourly averages, the maximum and the 99.5th percentile
// (nearest rank) of the hourly maxima, and the number of 24-hour slices of the window that have data.
func cpuStats(pts []cw.Point, start time.Time) (avg, max, p995 float64, days int) {
	maxima := make([]float64, 0, len(pts))
	slices := map[int64]bool{}
	sum := 0.0
	for _, p := range pts {
		sum += p.Average
		maxima = append(maxima, p.Maximum)
		slices[int64(p.Time.Sub(start)/(24*time.Hour))] = true
	}
	sort.Float64s(maxima)
	n := len(maxima)
	rank := int(math.Ceil(0.995 * float64(n)))
	if rank < 1 {
		rank = 1
	}
	return sum / float64(n), maxima[n-1], maxima[rank-1], len(slices)
}

func sumOf(pts []cw.Point) float64 {
	t := 0.0
	for _, p := range pts {
		t += p.Sum
	}
	return t
}
