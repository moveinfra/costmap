package gcp

import (
	"encoding/json"
	"math"
	"net/url"
	"sort"
	"time"

	"github.com/moveinfra/costmap/internal/model"
)

const (
	cpuWindow    = 30 * 24 * time.Hour // utilisation window, hourly points (720 at most per instance)
	cpuMetric    = "compute.googleapis.com/instance/cpu/utilization"
	sizeMetric   = "storage.googleapis.com/storage/total_bytes"
	sizeLookback = 3 * 24 * time.Hour // bucket sizes are written once a day
)

// series is one time series of a timeSeries.list answer.
type series struct {
	Metric struct {
		Labels map[string]string `json:"labels"`
	} `json:"metric"`
	Resource struct {
		Type   string            `json:"type"`
		Labels map[string]string `json:"labels"`
	} `json:"resource"`
	Points []struct {
		Interval struct {
			EndTime string `json:"endTime"`
		} `json:"interval"`
		Value struct {
			DoubleValue *float64 `json:"doubleValue"`
			Int64Value  *i64     `json:"int64Value"`
		} `json:"value"`
	} `json:"points"`
}

func (s *series) value(i int) (float64, bool) {
	v := s.Points[i].Value
	switch {
	case v.DoubleValue != nil:
		return *v.DoubleValue, true
	case v.Int64Value != nil:
		return float64(*v.Int64Value), true
	}
	return 0, false
}

// timeSeries reads every series of a metric in a window, aligned per period with the given aligner.
func (r *run) timeSeries(metric string, start, end time.Time, period, aligner string) ([]series, error) {
	q := url.Values{
		"filter":                       {`metric.type = "` + metric + `"`},
		"interval.startTime":           {start.UTC().Format(time.RFC3339)},
		"interval.endTime":             {end.UTC().Format(time.RFC3339)},
		"aggregation.alignmentPeriod":  {period},
		"aggregation.perSeriesAligner": {aligner},
	}
	var out []series
	err := r.c.pages(r.ctx, call{api: apiMonitoring, perm: "monitoring.timeSeries.list", path: r.projectPath() + "/timeSeries", query: q},
		func(raw json.RawMessage) (string, error) {
			var page struct {
				TimeSeries    []series `json:"timeSeries"`
				NextPageToken string   `json:"nextPageToken"`
			}
			if err := json.Unmarshal(raw, &page); err != nil {
				return "", err
			}
			out = append(out, page.TimeSeries...)
			return page.NextPageToken, nil
		})
	return out, err
}

// readMetrics reads CPU utilisation of the running instances (metrics "all") and the sizes of the buckets (metrics
// "all" and "cost") from Cloud Monitoring. A failure is a gap that does not lower the totals; the buckets then stay
// without a price and say why.
func (r *run) readMetrics() error {
	mode := r.opt.Metrics
	if mode == "" {
		mode = "all"
	}
	if mode == "off" {
		r.sizeErr = "Bucket sizes come from Cloud Monitoring, which this scan did not read (metrics off)."
		return nil
	}
	running := false
	for _, in := range r.instances {
		running = running || in.Status == "RUNNING"
	}
	if len(r.buckets) > 0 {
		if err := r.readSizes(); err != nil {
			return err
		}
	}
	if mode == "all" && running {
		return r.readCPU()
	}
	return nil
}

// metricsGap turns a failed Cloud Monitoring read into an info gap and returns its message.
func (r *run) metricsGap(scope, what string, err error) string {
	msg := err.Error()
	switch {
	case isDisabled(err):
		msg = disabledText(r.c, r.project, err, "to read "+what+", or scan with --metrics off")
	case isDenied(err):
		msg = "The credentials may not call monitoring.timeSeries.list, so " + what + " could not be read."
	}
	r.info(scope, msg)
	return msg
}

func (r *run) readSizes() error {
	r.event("bucket sizes", "scanning", 0, "")
	end := r.now.Truncate(time.Hour)
	ts, err := r.timeSeries(sizeMetric, end.Add(-sizeLookback), end, "86400s", "ALIGN_MAX")
	if err != nil {
		if ctxErr := r.ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		msg := r.metricsGap("bucket sizes", "bucket sizes", err)
		r.sizeErr = "The bucket size could not be read from Cloud Monitoring: " + msg
		return nil
	}
	r.sizes = map[string]map[string]float64{}
	for i := range ts {
		s := &ts[i]
		b, class := s.Resource.Labels["bucket_name"], s.Metric.Labels["storage_class"]
		if b == "" || len(s.Points) == 0 {
			continue
		}
		// Points come newest first; take the newest.
		newest, at := 0, ""
		for j := range s.Points {
			if e := s.Points[j].Interval.EndTime; e > at {
				newest, at = j, e
			}
		}
		v, ok := s.value(newest)
		if !ok || v < 0 {
			continue
		}
		if r.sizes[b] == nil {
			r.sizes[b] = map[string]float64{}
		}
		r.sizes[b][class] += v
	}
	r.event("bucket sizes", "done", len(r.sizes), "")
	return nil
}

func (r *run) readCPU() error {
	r.event("cpu utilisation", "scanning", 0, "")
	end := r.now.Truncate(time.Hour)
	start := end.Add(-cpuWindow)
	maxima, err := r.timeSeries(cpuMetric, start, end, "3600s", "ALIGN_MAX")
	var means []series
	if err == nil {
		means, err = r.timeSeries(cpuMetric, start, end, "3600s", "ALIGN_MEAN")
	}
	if err != nil {
		if ctxErr := r.ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		r.metricsGap("cpu utilisation", "CPU utilisation", err)
		return nil
	}
	r.cpu = cpuUsage(maxima, means)
	r.event("cpu utilisation", "done", len(r.cpu), "")
	return nil
}

// cpuUsage turns hourly maxima and hourly means (fractions 0..1, per instance id) into utilisation in percent: the
// average of the hourly means, the maximum and the 99.5th percentile of the hourly maxima (as the AWS collector),
// and the number of days with data.
func cpuUsage(maxima, means []series) map[string]*model.Usage {
	type acc struct {
		max, mean []float64
		days      map[string]bool
	}
	by := map[string]*acc{}
	get := func(id string) *acc {
		a := by[id]
		if a == nil {
			a = &acc{days: map[string]bool{}}
			by[id] = a
		}
		return a
	}
	for i := range maxima {
		s := &maxima[i]
		id := s.Resource.Labels["instance_id"]
		if id == "" {
			continue
		}
		a := get(id)
		for j := range s.Points {
			if v, ok := s.value(j); ok && v >= 0 {
				a.max = append(a.max, v*100)
				if t := parseTime(s.Points[j].Interval.EndTime); t != nil {
					a.days[t.Format("2006-01-02")] = true
				}
			}
		}
	}
	for i := range means {
		s := &means[i]
		id := s.Resource.Labels["instance_id"]
		if id == "" || by[id] == nil {
			continue
		}
		for j := range s.Points {
			if v, ok := s.value(j); ok && v >= 0 {
				by[id].mean = append(by[id].mean, v*100)
			}
		}
	}
	out := map[string]*model.Usage{}
	for id, a := range by {
		if len(a.max) == 0 {
			continue
		}
		u := &model.Usage{Days: len(a.days)}
		if u.Days > 30 {
			u.Days = 30
		}
		sort.Float64s(a.max)
		mx := round1(a.max[len(a.max)-1])
		p := round1(percentile(a.max, 99.5))
		u.CPUMax, u.CPUP99 = &mx, &p
		if len(a.mean) > 0 {
			sum := 0.0
			for _, v := range a.mean {
				sum += v
			}
			avg := round1(sum / float64(len(a.mean)))
			u.CPUAvg = &avg
		}
		out[id] = u
	}
	return out
}

// percentile returns the nearest-rank percentile of sorted values.
func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	k := int(math.Ceil(p/100*float64(len(sorted)))) - 1
	if k < 0 {
		k = 0
	}
	if k >= len(sorted) {
		k = len(sorted) - 1
	}
	return sorted[k]
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }
