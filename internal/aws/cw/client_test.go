package cw

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"
)

// fakeAPI records every request and answers from a function.
type fakeAPI struct {
	mu     sync.Mutex
	region string
	calls  []*cloudwatch.GetMetricStatisticsInput
	answer func(in *cloudwatch.GetMetricStatisticsInput) (*cloudwatch.GetMetricStatisticsOutput, error)
}

func (f *fakeAPI) GetMetricStatistics(_ context.Context, in *cloudwatch.GetMetricStatisticsInput,
	_ ...func(*cloudwatch.Options)) (*cloudwatch.GetMetricStatisticsOutput, error) {
	f.mu.Lock()
	f.calls = append(f.calls, in)
	f.mu.Unlock()
	if f.answer != nil {
		return f.answer(in)
	}
	return &cloudwatch.GetMetricStatisticsOutput{}, nil
}

func (f *fakeAPI) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// fakeCloud hands out one fakeAPI per region and counts how often the factory runs.
type fakeCloud struct {
	mu      sync.Mutex
	apis    map[string]*fakeAPI
	created map[string]int
	answer  func(in *cloudwatch.GetMetricStatisticsInput) (*cloudwatch.GetMetricStatisticsOutput, error)
}

func newFakeCloud() *fakeCloud {
	return &fakeCloud{apis: map[string]*fakeAPI{}, created: map[string]int{}}
}

func (c *fakeCloud) factory(region string) API {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.created[region]++
	a := &fakeAPI{region: region, answer: c.answer}
	c.apis[region] = a
	return a
}

func (c *fakeCloud) total() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, a := range c.apis {
		n += a.count()
	}
	return n
}

var testNow = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

func newTestClient(cloud *fakeCloud, mode string, budget int) *Client {
	c := NewWithAPI(cloud.factory, mode, budget)
	c.now = func() time.Time { return testNow }
	return c
}

func hourly(region string) Request {
	return Request{
		Region: region, Namespace: "AWS/EC2", Metric: "CPUUtilization",
		Dimensions: map[string]string{"InstanceId": "i-0123456789abcdef0"},
		Stats:      []string{"Average", "Maximum"},
		Period:     time.Hour,
		Start:      testNow.Add(-14 * 24 * time.Hour), End: testNow,
	}
}

func TestModes(t *testing.T) {
	tests := []struct {
		mode        string
		cost, usage bool // whether a request of that class is sent
	}{
		{"all", true, true},
		{"", true, true},
		{"cost", true, false},
		{"off", false, false},
		{"none", false, false},
		{"ALL", false, false},
	}
	for _, tc := range tests {
		t.Run("mode "+tc.mode, func(t *testing.T) {
			cloud := newFakeCloud()
			c := newTestClient(cloud, tc.mode, 10)
			for _, k := range []struct {
				class Class
				want  bool
			}{{ForCost, tc.cost}, {ForUtilisation, tc.usage}} {
				before := cloud.total()
				_, err := c.Get(context.Background(), k.class, hourly("eu-central-1"))
				if k.want {
					if err != nil {
						t.Fatalf("class %d: unexpected error %v", k.class, err)
					}
					if cloud.total() != before+1 {
						t.Fatalf("class %d: expected one request", k.class)
					}
				} else {
					if !errors.Is(err, ErrDisabled) {
						t.Fatalf("class %d: got %v, want ErrDisabled", k.class, err)
					}
					if cloud.total() != before {
						t.Fatalf("class %d: a disabled request reached CloudWatch", k.class)
					}
				}
			}
			sent, _ := c.Used()
			if sent != cloud.total() {
				t.Fatalf("Used reports %d sent, the API saw %d", sent, cloud.total())
			}
		})
	}
}

func TestBudget(t *testing.T) {
	cloud := newFakeCloud()
	c := newTestClient(cloud, "all", 2)
	for i := 0; i < 2; i++ {
		if _, err := c.Get(context.Background(), ForCost, hourly("eu-central-1")); err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	if _, err := c.Get(context.Background(), ForCost, hourly("us-east-1")); !errors.Is(err, ErrBudget) {
		t.Fatalf("got %v, want ErrBudget", err)
	}
	if sent, budget := c.Used(); sent != 2 || budget != 2 {
		t.Fatalf("Used = %d, %d; want 2, 2", sent, budget)
	}
	if cloud.total() != 2 {
		t.Fatalf("API saw %d requests, want 2", cloud.total())
	}
}

func TestDefaultBudget(t *testing.T) {
	for _, b := range []int{0, -5} {
		c := NewWithAPI(newFakeCloud().factory, "all", b)
		if _, budget := c.Used(); budget != 5000 {
			t.Fatalf("budget %d gave %d, want 5000", b, budget)
		}
	}
	if _, ok := New(awssdk.Config{}, "off", 0).(*Client); !ok {
		t.Fatal("New must return *Client")
	}
}

func TestBudgetIsSafeUnderConcurrency(t *testing.T) {
	cloud := newFakeCloud()
	c := newTestClient(cloud, "all", 50)
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, refused := 0, 0
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := c.Get(context.Background(), ForCost, hourly([]string{"eu-central-1", "us-east-1", "eu-west-1"}[i%3]))
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case errors.Is(err, ErrBudget):
				refused++
			default:
				t.Errorf("unexpected error %v", err)
			}
		}(i)
	}
	wg.Wait()
	if ok != 50 || refused != 150 || cloud.total() != 50 {
		t.Fatalf("ok %d, refused %d, API saw %d; want 50, 150, 50", ok, refused, cloud.total())
	}
	for region, n := range cloud.created {
		if n != 1 {
			t.Fatalf("client for %s created %d times, want once", region, n)
		}
	}
}

func TestDatapointLimitSplitsTheWindow(t *testing.T) {
	cloud := newFakeCloud()
	c := newTestClient(cloud, "all", 100)
	r := hourly("eu-central-1")
	r.Period = time.Minute // 14 days of minutes = 20,160 datapoints = 14 calls of 1,440
	if _, err := c.Get(context.Background(), ForUtilisation, r); err != nil {
		t.Fatal(err)
	}
	calls := cloud.apis["eu-central-1"].calls
	if len(calls) != 14 {
		t.Fatalf("got %d calls, want 14", len(calls))
	}
	next := r.Start
	for i, in := range calls {
		if !in.StartTime.Equal(next) {
			t.Fatalf("call %d starts at %s, want %s (windows must not overlap or leave holes)", i, in.StartTime, next)
		}
		points := in.EndTime.Sub(*in.StartTime) / (time.Duration(*in.Period) * time.Second)
		if points < 1 || points > MaxDatapoints {
			t.Fatalf("call %d asks for %d datapoints", i, points)
		}
		next = *in.EndTime
	}
	if !next.Equal(r.End) {
		t.Fatalf("last call ends at %s, want %s", next, r.End)
	}
	if sent, _ := c.Used(); sent != 14 {
		t.Fatalf("sent = %d, want 14", sent)
	}
}

func TestExactly1440PointsIsOneCall(t *testing.T) {
	cloud := newFakeCloud()
	c := newTestClient(cloud, "all", 10)
	r := hourly("eu-central-1")
	r.Period = time.Minute
	r.Start = r.End.Add(-1440 * time.Minute)
	if _, err := c.Get(context.Background(), ForCost, r); err != nil {
		t.Fatal(err)
	}
	if cloud.total() != 1 {
		t.Fatalf("got %d calls, want 1", cloud.total())
	}
	r.Start = r.Start.Add(-time.Minute)
	if _, err := c.Get(context.Background(), ForCost, r); err != nil {
		t.Fatal(err)
	}
	if cloud.total() != 3 {
		t.Fatalf("got %d calls in total, want 3", cloud.total())
	}
}

func TestSplitWindowNeedsTheWholeBudget(t *testing.T) {
	cloud := newFakeCloud()
	c := newTestClient(cloud, "all", 13)
	r := hourly("eu-central-1")
	r.Period = time.Minute
	if _, err := c.Get(context.Background(), ForUtilisation, r); !errors.Is(err, ErrBudget) {
		t.Fatalf("got %v, want ErrBudget", err)
	}
	if cloud.total() != 0 {
		t.Fatalf("%d requests were sent although the budget could not cover the window", cloud.total())
	}
	if sent, _ := c.Used(); sent != 0 {
		t.Fatalf("sent = %d, want 0", sent)
	}
}

func TestValidationSendsNothing(t *testing.T) {
	tests := []struct {
		name string
		edit func(r *Request)
	}{
		{"no region", func(r *Request) { r.Region = "" }},
		{"no namespace", func(r *Request) { r.Namespace = "" }},
		{"no metric", func(r *Request) { r.Metric = "" }},
		{"no statistics", func(r *Request) { r.Stats = nil }},
		{"six statistics", func(r *Request) {
			r.Stats = []string{"Average", "Maximum", "Minimum", "Sum", "SampleCount", "Average"}
		}},
		{"percentile", func(r *Request) { r.Stats = []string{"p99"} }},
		{"period not a multiple of 60", func(r *Request) { r.Period = 90 * time.Second }},
		{"zero period", func(r *Request) { r.Period = 0 }},
		{"end before start", func(r *Request) { r.End = r.Start.Add(-time.Hour) }},
		{"empty window", func(r *Request) { r.End = r.Start }},
		{"minute period older than 15 days", func(r *Request) {
			r.Start = testNow.Add(-16 * 24 * time.Hour)
			r.Period = time.Minute
		}},
		{"five-minute period older than 63 days", func(r *Request) {
			r.Start = testNow.Add(-64 * 24 * time.Hour)
			r.Period = 5 * time.Minute
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cloud := newFakeCloud()
			c := newTestClient(cloud, "all", 1000)
			r := hourly("eu-central-1")
			tc.edit(&r)
			_, err := c.Get(context.Background(), ForCost, r)
			if err == nil || errors.Is(err, ErrBudget) || errors.Is(err, ErrDisabled) {
				t.Fatalf("got %v, want a validation error", err)
			}
			if sent, _ := c.Used(); sent != 0 || cloud.total() != 0 {
				t.Fatalf("an invalid request was counted or sent")
			}
		})
	}
}

func TestOlderWindowsAcceptCoarserPeriods(t *testing.T) {
	cloud := newFakeCloud()
	c := newTestClient(cloud, "all", 10)
	r := hourly("eu-central-1")
	r.Start = testNow.Add(-30 * 24 * time.Hour)
	r.Period = 24 * time.Hour
	if _, err := c.Get(context.Background(), ForCost, r); err != nil {
		t.Fatal(err)
	}
	r.Start = testNow.Add(-90 * 24 * time.Hour)
	if _, err := c.Get(context.Background(), ForCost, r); err != nil {
		t.Fatal(err)
	}
}

func TestRequestMappingAndSortedPoints(t *testing.T) {
	cloud := newFakeCloud()
	t0 := testNow.Add(-3 * time.Hour)
	cloud.answer = func(*cloudwatch.GetMetricStatisticsInput) (*cloudwatch.GetMetricStatisticsOutput, error) {
		return &cloudwatch.GetMetricStatisticsOutput{Datapoints: []types.Datapoint{
			{Timestamp: awssdk.Time(t0.Add(2 * time.Hour)), Average: awssdk.Float64(3), Maximum: awssdk.Float64(9)},
			{Timestamp: awssdk.Time(t0), Average: awssdk.Float64(1), Sum: awssdk.Float64(10), SampleCount: awssdk.Float64(4)},
			{Average: awssdk.Float64(99)}, // no timestamp: dropped
			{Timestamp: awssdk.Time(t0.Add(time.Hour)), Minimum: awssdk.Float64(0.5)},
		}}, nil
	}
	c := newTestClient(cloud, "all", 10)
	r := Request{
		Region: "global", Namespace: "AWS/S3", Metric: "BucketSizeBytes",
		Dimensions: map[string]string{"StorageType": "StandardStorage", "BucketName": "example-bucket"},
		Stats:      []string{"Average", "Average", "Sum"},
		Period:     24 * time.Hour, Start: testNow.Add(-72 * time.Hour), End: testNow, Unit: "Bytes",
	}
	points, err := c.Get(context.Background(), ForCost, r)
	if err != nil {
		t.Fatal(err)
	}
	if len(points) != 3 {
		t.Fatalf("got %d points, want 3", len(points))
	}
	for i := 1; i < len(points); i++ {
		if !points[i-1].Time.Before(points[i].Time) {
			t.Fatalf("points are not sorted by time: %v", points)
		}
	}
	if points[0].Average != 1 || points[0].Sum != 10 || points[0].Samples != 4 || points[1].Minimum != 0.5 || points[2].Maximum != 9 {
		t.Fatalf("wrong values: %+v", points)
	}

	api, ok := cloud.apis["us-east-1"]
	if !ok || len(cloud.apis) != 1 {
		t.Fatalf("region global must be read in us-east-1, got clients %v", cloud.created)
	}
	in := api.calls[0]
	if *in.Namespace != "AWS/S3" || *in.MetricName != "BucketSizeBytes" || *in.Period != 86400 || in.Unit != types.StandardUnitBytes {
		t.Fatalf("wrong request: %+v", in)
	}
	if len(in.Dimensions) != 2 || *in.Dimensions[0].Name != "BucketName" || *in.Dimensions[1].Name != "StorageType" ||
		*in.Dimensions[0].Value != "example-bucket" {
		t.Fatalf("dimensions must be complete and sorted by name: %+v", in.Dimensions)
	}
	if len(in.Statistics) != 2 || in.Statistics[0] != types.StatisticAverage || in.Statistics[1] != types.StatisticSum {
		t.Fatalf("statistics must be de-duplicated: %v", in.Statistics)
	}
}

func TestFailedRequestCountsAndReleasesTheRest(t *testing.T) {
	cloud := newFakeCloud()
	boom := errors.New("boom")
	n := 0
	cloud.answer = func(*cloudwatch.GetMetricStatisticsInput) (*cloudwatch.GetMetricStatisticsOutput, error) {
		n++
		if n == 2 {
			return nil, boom
		}
		return nil, nil // a nil answer must not crash
	}
	c := newTestClient(cloud, "all", 100)
	r := hourly("eu-central-1")
	r.Period = time.Minute // 14 calls
	if _, err := c.Get(context.Background(), ForCost, r); !errors.Is(err, boom) {
		t.Fatalf("got %v, want the API error", err)
	}
	if sent, _ := c.Used(); sent != 2 || cloud.total() != 2 {
		t.Fatalf("sent = %d, API saw %d; want 2 and 2", sent, cloud.total())
	}
}

func TestCancelledContextSendsNothing(t *testing.T) {
	cloud := newFakeCloud()
	c := newTestClient(cloud, "all", 10)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Get(ctx, ForCost, hourly("eu-central-1")); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
	if sent, _ := c.Used(); sent != 0 || cloud.total() != 0 {
		t.Fatal("a cancelled request was counted or sent")
	}
}
