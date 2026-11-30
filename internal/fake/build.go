package fake

import (
	"fmt"
	"math/rand"
	"strings"
	"time"

	"github.com/moveinfra/costmap/internal/model"
)

// Fixed seeds: the made-up ids are the same in every scan.
const (
	seedAWS     = 20261129
	seedUpCloud = 20261130
)

const day = 24 * time.Hour

// builder collects the resources of a sample, grouped by progress scope, in a fixed order.
type builder struct {
	now     time.Time
	rnd     *rand.Rand
	steps   []*step
	byScope map[string]*step
}

func newBuilder(now time.Time, seed int64) *builder {
	return &builder{now: now.UTC(), rnd: rand.New(rand.NewSource(seed)), byScope: map[string]*step{}}
}

// declare fixes the order of the progress scopes. A scope that gets no resources is still reported, with count 0.
func (b *builder) declare(scopes ...string) {
	for _, s := range scopes {
		b.step(s)
	}
}

func (b *builder) step(scope string) *step {
	if st, ok := b.byScope[scope]; ok {
		return st
	}
	st := &step{scope: scope}
	b.byScope[scope] = st
	b.steps = append(b.steps, st)
	return st
}

// add files a resource under a progress scope and returns its id.
func (b *builder) add(scope string, r model.Resource) string {
	if len(r.Attrs) == 0 {
		r.Attrs = nil
	}
	if len(r.Tags) == 0 {
		r.Tags = nil
	}
	st := b.step(scope)
	st.resources = append(st.resources, r)
	return r.ID
}

// find returns the resource with the given id, or nil.
func (b *builder) find(id string) *model.Resource {
	for _, st := range b.steps {
		for i := range st.resources {
			if st.resources[i].ID == id {
				return &st.resources[i]
			}
		}
	}
	return nil
}

// hex returns n made-up lower-case hexadecimal digits.
func (b *builder) hex(n int) string {
	const digits = "0123456789abcdef"
	var sb strings.Builder
	for i := 0; i < n; i++ {
		sb.WriteByte(digits[b.rnd.Intn(len(digits))])
	}
	return sb.String()
}

// alnum returns n made-up characters as AWS uses them in secret suffixes and hosted zone ids.
func (b *builder) alnum(n int, alphabet string) string {
	var sb strings.Builder
	for i := 0; i < n; i++ {
		sb.WriteByte(alphabet[b.rnd.Intn(len(alphabet))])
	}
	return sb.String()
}

// uuid returns a made-up version 4 uuid. prefix replaces its first characters (UpCloud uuids start with a type code).
func (b *builder) uuid(prefix string) string {
	first := prefix + b.hex(8-len(prefix))
	return fmt.Sprintf("%s-%s-4%s-8%s-%s", first, b.hex(4), b.hex(3), b.hex(3), b.hex(12))
}

// ago returns the time the given number of days before the scan, to the second.
func (b *builder) ago(days float64) *time.Time {
	t := b.now.Add(-time.Duration(days * float64(day))).Truncate(time.Second)
	return &t
}

func ptr(v float64) *float64 { return &v }

// tags builds a tag map from key, value pairs and drops empty values.
func tags(kv ...string) map[string]string {
	out := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] != "" {
			out[kv[i]] = kv[i+1]
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// attrs builds an attribute map from key, value pairs and drops empty values.
func attrs(kv ...string) map[string]string {
	out := tags(kv...)
	if out == nil {
		return map[string]string{}
	}
	return out
}

// usd formats a USD unit price without losing small values, with at least two decimals.
func usd(v float64) string {
	s := strings.TrimRight(fmt.Sprintf("%.10f", v), "0")
	if strings.HasSuffix(s, ".") {
		s += "0"
	}
	if i := strings.IndexByte(s, '.'); i >= 0 && len(s)-i-1 < 2 {
		s += "0"
	}
	return "$" + s
}

// num formats a quantity with at most three decimals and no trailing zeros. Every quantity of the sample has at most
// three decimals, so the formula text carries the exact value.
func num(v float64) string {
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.3f", v), "0"), ".")
}

// rate formats an hourly price in currency units with at most eight decimals and no trailing zeros.
func rate(v float64) string {
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.8f", v), "0"), ".")
}

func itoa(v int) string { return fmt.Sprintf("%d", v) }
