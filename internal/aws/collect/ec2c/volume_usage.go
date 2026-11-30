package ec2c

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/cw"
	"github.com/moveinfra/costmap/internal/model"
)

// diskWindow is the look-back of the idle-volume check, read as daily sums (docs/research/aws-inventory.md 6.2).
const diskWindow = 14 * 24 * time.Hour

// addVolumeUsage reads the read and write operation counts of the volumes marked in measure. Only attached data
// volumes of running instances are marked: nothing else can be called idle, and each volume costs two requests of the
// scan's budget. Volumes younger than the window are skipped for the same reason.
func addVolumeUsage(ctx context.Context, e *collect.Env, rs []model.Resource, measure []bool) {
	if e.Metrics == nil || e.Now == nil {
		return
	}
	end := e.Now().UTC().Truncate(time.Hour)
	var idx []int
	for i := range rs {
		c := rs[i].Created
		if i < len(measure) && measure[i] && c != nil && !c.IsZero() && !c.After(end.Add(-diskWindow)) {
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
				u, complete := volumeUsage(ctx, e, st, rs[i].ShortID, end)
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
	scope := e.Region + " / ebs metrics"
	switch {
	case st.budget:
		e.Gap(model.Gap{Scope: scope, Status: model.GapSkipped, Message: fmt.Sprintf(
			"The metric request budget of this scan was used up; disk activity was not read for %d of %d attached data volumes, so they are not checked for being idle.", st.skipped, len(idx))})
	case st.fails > 0:
		e.Gap(model.Gap{Scope: scope, Status: model.GapPartial, Message: fmt.Sprintf(
			"CloudWatch metrics could not be read (%s); disk activity was not read for %d of %d attached data volumes, so they are not checked for being idle.", safeErr(st.firstErr), st.skipped, len(idx))})
	}
}

// volumeUsage sends two requests for one volume. It returns a usage only when both metrics have datapoints: a count
// of reads without the writes (or the other way round) would make a busy volume look idle. complete is false when a
// request was not sent or failed for a reason other than metrics being switched off.
func volumeUsage(ctx context.Context, e *collect.Env, st *usageState, volumeID string, end time.Time) (u *model.Usage, complete bool) {
	start := end.Add(-diskWindow)
	complete = true
	get := func(metric string) ([]cw.Point, bool) {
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
			Region: e.Region, Namespace: "AWS/EBS", Metric: metric, Dimensions: map[string]string{"VolumeId": volumeID},
			Stats: []string{"Sum"}, Period: 24 * time.Hour, Start: start, End: end,
		})
		if !st.note(err) {
			if !errors.Is(err, cw.ErrDisabled) {
				complete = false
			}
			return nil, false
		}
		return pts, true
	}
	reads, ok := get("VolumeReadOps")
	if !ok {
		return nil, complete
	}
	writes, ok := get("VolumeWriteOps")
	if !ok {
		return nil, complete
	}
	if len(reads) == 0 || len(writes) == 0 {
		return nil, complete
	}
	readOps, writeOps := sumOf(reads), sumOf(writes)
	if !(readOps >= 0 && writeOps >= 0) { // also refuses NaN
		return nil, complete
	}
	// A day counts when both metrics have a datapoint in it. The sums take every datapoint returned.
	readDays, days := daySlices(reads, start), 0
	for d := range daySlices(writes, start) {
		if readDays[d] {
			days++
		}
	}
	return &model.Usage{Days: days, Extra: map[string]float64{"read_ops": readOps, "write_ops": writeOps}}, complete
}

// daySlices returns the 24-hour slices of the window, counted from start, that have a datapoint.
func daySlices(pts []cw.Point, start time.Time) map[int64]bool {
	out := map[int64]bool{}
	for _, p := range pts {
		if p.Time.Before(start) {
			continue
		}
		out[int64(p.Time.Sub(start)/(24*time.Hour))] = true
	}
	return out
}
