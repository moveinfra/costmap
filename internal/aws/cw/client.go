package cw

import (
	"context"
	"fmt"
	"math"
	"sort"
	"sync"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"
)

// DefaultBudget is the number of GetMetricStatistics requests one scan may send when the caller gives no budget.
// At the price above the free tier ($0.01 per 1,000 requests) this is at most about 5 cents.
const DefaultBudget = 5000

// MaxDatapoints is the CloudWatch limit of datapoints one GetMetricStatistics call may return.
const MaxDatapoints = 1440

// Metric modes, the values of provider.Options.Metrics.
const (
	ModeAll  = "all"  // cost and utilisation metrics
	ModeCost = "cost" // only the metrics needed to price usage
	ModeOff  = "off"  // no CloudWatch request at all
)

// API is the single CloudWatch operation this package uses. *cloudwatch.Client satisfies it; tests use a fake.
// GetMetricData is deliberately absent: it is always billed.
type API interface {
	GetMetricStatistics(ctx context.Context, in *cloudwatch.GetMetricStatisticsInput,
		optFns ...func(*cloudwatch.Options)) (*cloudwatch.GetMetricStatisticsOutput, error)
}

// Client implements Metrics with one CloudWatch client per region and a request budget shared by the whole scan.
type Client struct {
	mode   string
	budget int
	newAPI func(region string) API
	now    func() time.Time

	mu      sync.Mutex
	sent    int
	clients map[string]API
}

// New returns the Metrics implementation for one scan. mode is "all", "cost" or "off"; an empty mode means "all" and
// any other value switches metrics off. A budget of zero or less means DefaultBudget.
func New(cfg awssdk.Config, mode string, budget int) Metrics {
	return NewWithAPI(func(region string) API {
		return cloudwatch.NewFromConfig(cfg, func(o *cloudwatch.Options) { o.Region = region })
	}, mode, budget)
}

// NewWithAPI is New with the CloudWatch client factory supplied by the caller. newAPI is called at most once per
// region. It exists for tests.
func NewWithAPI(newAPI func(region string) API, mode string, budget int) *Client {
	if budget <= 0 {
		budget = DefaultBudget
	}
	return &Client{
		mode:    normalMode(mode),
		budget:  budget,
		newAPI:  newAPI,
		now:     time.Now,
		clients: map[string]API{},
	}
}

func normalMode(mode string) string {
	switch mode {
	case "", ModeAll:
		return ModeAll
	case ModeCost:
		return ModeCost
	}
	return ModeOff
}

// Used returns how many requests this scan has sent so far and the budget.
func (c *Client) Used() (sent, budget int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sent, c.budget
}

// Get reads the datapoints of one metric, sorted by time. A window longer than 1,440 periods is read with several
// requests; each request counts against the budget, and when the budget cannot cover all of them none is sent and
// ErrBudget is returned. A request that fails still counts. Region "global" is read in us-east-1, where the metrics
// of global services live.
func (c *Client) Get(ctx context.Context, class Class, r Request) ([]Point, error) {
	if c.mode == ModeOff || (c.mode == ModeCost && class != ForCost) {
		return nil, ErrDisabled
	}
	if r.Region == "global" {
		r.Region = "us-east-1"
	}
	stats, err := c.validate(r)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	periods := int(math.Ceil(float64(r.End.Sub(r.Start)) / float64(r.Period)))
	calls := (periods + MaxDatapoints - 1) / MaxDatapoints
	if !c.reserve(calls) {
		return nil, ErrBudget
	}
	api := c.api(r.Region)

	dims := make([]types.Dimension, 0, len(r.Dimensions))
	for k, v := range r.Dimensions {
		dims = append(dims, types.Dimension{Name: awssdk.String(k), Value: awssdk.String(v)})
	}
	sort.Slice(dims, func(i, j int) bool { return *dims[i].Name < *dims[j].Name })

	var out []Point
	for i := 0; i < calls; i++ {
		if err := ctx.Err(); err != nil {
			c.release(calls - i)
			return nil, err
		}
		start := r.Start.Add(time.Duration(i*MaxDatapoints) * r.Period)
		end := start.Add(MaxDatapoints * r.Period)
		if end.After(r.End) {
			end = r.End
		}
		in := &cloudwatch.GetMetricStatisticsInput{
			Namespace:  awssdk.String(r.Namespace),
			MetricName: awssdk.String(r.Metric),
			Dimensions: dims,
			StartTime:  awssdk.Time(start),
			EndTime:    awssdk.Time(end),
			Period:     awssdk.Int32(int32(r.Period / time.Second)),
			Statistics: stats,
		}
		if r.Unit != "" {
			in.Unit = types.StandardUnit(r.Unit)
		}
		res, err := api.GetMetricStatistics(ctx, in)
		if err != nil {
			c.release(calls - i - 1)
			return nil, fmt.Errorf("cloudwatch GetMetricStatistics %s %s in %s: %w", r.Namespace, r.Metric, r.Region, err)
		}
		if res == nil {
			continue
		}
		for _, d := range res.Datapoints {
			if d.Timestamp == nil {
				continue
			}
			out = append(out, Point{
				Time:    *d.Timestamp,
				Average: awssdk.ToFloat64(d.Average),
				Maximum: awssdk.ToFloat64(d.Maximum),
				Minimum: awssdk.ToFloat64(d.Minimum),
				Sum:     awssdk.ToFloat64(d.Sum),
				Samples: awssdk.ToFloat64(d.SampleCount),
			})
		}
	}
	// CloudWatch does not return datapoints in chronological order.
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	return out, nil
}

// validate rejects requests CloudWatch would refuse or answer with nothing, before they cost a request.
func (c *Client) validate(r Request) ([]types.Statistic, error) {
	if r.Region == "" || r.Namespace == "" || r.Metric == "" {
		return nil, fmt.Errorf("metric request needs a region, a namespace and a metric name")
	}
	if len(r.Stats) == 0 || len(r.Stats) > 5 {
		return nil, fmt.Errorf("metric request %s %s needs 1 to 5 statistics, got %d", r.Namespace, r.Metric, len(r.Stats))
	}
	stats := make([]types.Statistic, 0, len(r.Stats))
	seen := map[string]bool{}
	for _, s := range r.Stats {
		switch types.Statistic(s) {
		case types.StatisticAverage, types.StatisticMaximum, types.StatisticMinimum, types.StatisticSum,
			types.StatisticSampleCount:
		default:
			return nil, fmt.Errorf("metric request %s %s: unknown statistic %q", r.Namespace, r.Metric, s)
		}
		if !seen[s] {
			seen[s] = true
			stats = append(stats, types.Statistic(s))
		}
	}
	if r.Period < time.Minute || r.Period%time.Minute != 0 {
		return nil, fmt.Errorf("metric request %s %s: period %s is not a multiple of 60 seconds", r.Namespace, r.Metric, r.Period)
	}
	if r.Period/time.Second > math.MaxInt32 {
		return nil, fmt.Errorf("metric request %s %s: period %s is too long", r.Namespace, r.Metric, r.Period)
	}
	if r.Start.IsZero() || !r.End.After(r.Start) {
		return nil, fmt.Errorf("metric request %s %s: the end time must be after the start time", r.Namespace, r.Metric)
	}
	// CloudWatch keeps 60-second points for 15 days and 300-second points for 63 days. A finer period than the data
	// that is left returns no datapoints, which would read as "no usage".
	age := c.now().Sub(r.Start)
	switch {
	case age > 63*24*time.Hour && r.Period%time.Hour != 0:
		return nil, fmt.Errorf("metric request %s %s: a window starting more than 63 days ago needs a period that is a multiple of 3600 seconds", r.Namespace, r.Metric)
	case age > 15*24*time.Hour && r.Period%(5*time.Minute) != 0:
		return nil, fmt.Errorf("metric request %s %s: a window starting more than 15 days ago needs a period that is a multiple of 300 seconds", r.Namespace, r.Metric)
	}
	return stats, nil
}

func (c *Client) reserve(n int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sent+n > c.budget {
		return false
	}
	c.sent += n
	return true
}

// release gives back reserved requests that were never sent.
func (c *Client) release(n int) {
	if n <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent -= n
}

func (c *Client) api(region string) API {
	c.mu.Lock()
	defer c.mu.Unlock()
	a, ok := c.clients[region]
	if !ok {
		a = c.newAPI(region)
		c.clients[region] = a
	}
	return a
}
