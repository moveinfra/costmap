package aws

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
)

// Limits of one scan. Throttle buckets are per region, so regions do not compete with each other.
const (
	maxParallelRegions    = 6
	maxParallelCollectors = 4
	collectorTimeout      = 5 * time.Minute
	// transientRetries is how often a collector is run again after a failure that the classifier calls transient.
	transientRetries = 2
)

// task is one step of a scan inside a region: a registered collector or one of the provider's own steps.
type task struct {
	name string
	run  func(ctx context.Context, e *collect.Env) ([]model.Resource, error)
	// fail, when set, receives the classified failure instead of the scan's gap list. It is used by steps whose
	// failure does not hide resources (the Reserved Instances check).
	fail func(region string, status model.GapStatus, message string)
}

// group is the work of one region, or of the pseudo region "global".
type group struct {
	region string // region code, or "global"
	tasks  []task
}

// runner executes groups with bounded parallelism and turns failures into gaps.
type runner struct {
	maxRegions   int
	maxPerRegion int
	timeout      time.Duration
	// env returns the environment of a region without the Gap function, which the runner sets per task.
	env      func(region string) collect.Env
	emit     func(provider.Event)
	classify func(ctx context.Context, region string, err error) (model.GapStatus, string)
	// transient, when set, says whether a failed collector should be run again (at most transientRetries times).
	transient func(ctx context.Context, err error) bool
	// pause is the wait before a collector is run again; it grows with every attempt.
	pause time.Duration
}

type taskResult struct {
	resources []model.Resource
	gaps      []model.Gap
}

// run executes every task and returns the resources and gaps in a stable order: groups in the order given, tasks in
// the order given, each collector's resources in the order it returned them. When ctx is cancelled it stops starting
// tasks and returns without waiting for collectors that are slow to notice.
func (r *runner) run(ctx context.Context, groups []group) ([]model.Resource, []model.Gap) {
	results := make([][]taskResult, len(groups))
	for i, g := range groups {
		results[i] = make([]taskResult, len(g.tasks))
	}
	var (
		mu     sync.Mutex
		closed bool
		wg     sync.WaitGroup
	)
	regionSlots := make(chan struct{}, max(1, r.maxRegions))

	for gi := range groups {
		wg.Add(1)
		go func(gi int) {
			defer wg.Done()
			select {
			case regionSlots <- struct{}{}:
				defer func() { <-regionSlots }()
			case <-ctx.Done():
				return
			}
			g := groups[gi]
			taskSlots := make(chan struct{}, max(1, r.maxPerRegion))
			var gwg sync.WaitGroup
			for ti := range g.tasks {
				select {
				case taskSlots <- struct{}{}:
				case <-ctx.Done():
					gwg.Wait()
					return
				}
				gwg.Add(1)
				go func(ti int) {
					defer gwg.Done()
					defer func() { <-taskSlots }()
					if ctx.Err() != nil {
						return
					}
					res := r.runTask(ctx, g.region, g.tasks[ti])
					mu.Lock()
					if !closed {
						results[gi][ti] = res
					}
					mu.Unlock()
				}(ti)
			}
			gwg.Wait()
		}(gi)
	}

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}

	mu.Lock()
	closed = true
	defer mu.Unlock()
	var (
		resources []model.Resource
		gaps      []model.Gap
	)
	for gi := range results {
		for ti := range results[gi] {
			resources = append(resources, results[gi][ti].resources...)
			gaps = append(gaps, results[gi][ti].gaps...)
		}
	}
	return resources, gaps
}

// runTask runs one task with its own timeout and reports its progress.
func (r *runner) runTask(ctx context.Context, region string, t task) taskResult {
	scope := region + " / " + t.name
	r.event(provider.Event{Scope: scope, Status: "scanning"})

	var (
		gmu  sync.Mutex
		gaps []model.Gap
	)
	env := r.env(region)
	env.Gap = func(g model.Gap) {
		if g.Scope == "" {
			g.Scope = scope
		}
		if g.Status == "" {
			g.Status = model.GapPartial
		}
		gmu.Lock()
		gaps = append(gaps, g)
		gmu.Unlock()
	}

	tctx := ctx
	if r.timeout > 0 {
		var cancel context.CancelFunc
		tctx, cancel = context.WithTimeout(ctx, r.timeout)
		defer cancel()
	}
	var (
		resources []model.Resource
		err       error
	)
	for attempt := 0; ; attempt++ {
		resources, err = safeRun(tctx, t, &env)
		if err == nil || attempt >= transientRetries || tctx.Err() != nil || r.transient == nil || !r.transient(tctx, err) {
			break
		}
		// Start again from nothing: gaps recorded by the failed attempt would be recorded twice.
		gmu.Lock()
		gaps = nil
		gmu.Unlock()
		select {
		case <-time.After(time.Duration(attempt+1) * r.pause):
		case <-tctx.Done():
		}
	}

	gmu.Lock()
	out := taskResult{resources: resources, gaps: append([]model.Gap(nil), gaps...)}
	gmu.Unlock()

	if err == nil {
		r.event(provider.Event{Scope: scope, Status: "done", Count: len(resources)})
		return out
	}
	if ctx.Err() != nil {
		// The whole scan was cancelled; its result is discarded by the caller.
		r.event(provider.Event{Scope: scope, Status: "failed", Message: "Cancelled."})
		return out
	}
	status, message := r.classify(ctx, region, err)
	if t.fail != nil {
		t.fail(region, status, message)
	} else {
		out.gaps = append(out.gaps, model.Gap{Scope: scope, Status: status, Message: message})
	}
	r.event(provider.Event{Scope: scope, Status: eventStatus(status), Count: len(resources), Message: message})
	return out
}

func (r *runner) event(ev provider.Event) {
	if r.emit != nil {
		r.emit(ev)
	}
}

// safeRun calls the collector and converts a panic into an error, so one faulty collector cannot stop the scan.
func safeRun(ctx context.Context, t task, e *collect.Env) (resources []model.Resource, err error) {
	defer func() {
		if p := recover(); p != nil {
			resources = nil
			err = fmt.Errorf("collector %s stopped unexpectedly: %s", t.name, shorten(fmt.Sprint(p)))
		}
	}()
	return t.run(ctx, e)
}

// eventStatus maps a gap status to the progress vocabulary of provider.Event.
func eventStatus(s model.GapStatus) string {
	switch s {
	case model.GapDenied:
		return "denied"
	case model.GapUnavailable, model.GapSkipped:
		return "skipped"
	}
	return "failed"
}
