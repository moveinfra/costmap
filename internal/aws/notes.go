package aws

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/moveinfra/costmap/internal/model"
)

// savingsPlansNote is always added: the Savings Plans API client is not among this project's dependencies, so the
// check cannot be made, and saying nothing would read as "there are none".
const savingsPlansNote = "Savings Plans were not checked. If the account has any, list prices overstate compute."

// commitmentLog gathers the per-region results of the Reserved Instances check.
type commitmentLog struct {
	mu      sync.Mutex
	active  map[string]int
	unknown map[string]model.GapStatus
}

func (c *commitmentLog) found(region string, instances int) {
	if instances <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active == nil {
		c.active = map[string]int{}
	}
	c.active[region] += instances
}

// failed records that a region could not be checked. This is a note, not a gap: no resource is hidden by it.
func (c *commitmentLog) failed(region string, status model.GapStatus, _ string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.unknown == nil {
		c.unknown = map[string]model.GapStatus{}
	}
	c.unknown[region] = status
}

// notes returns the account notes about Reserved Instances.
func (c *commitmentLog) notes() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	if len(c.active) > 0 {
		regions := sortedKeys(c.active)
		parts := make([]string, 0, len(regions))
		for _, r := range regions {
			parts = append(parts, fmt.Sprintf("%d in %s", c.active[r], r))
		}
		out = append(out, "Active Reserved Instances exist ("+strings.Join(parts, ", ")+
			"): list prices overstate compute, because CostMap does not apply reservation discounts.")
	}
	if len(c.unknown) > 0 {
		regions := sortedKeys(c.unknown)
		parts := make([]string, 0, len(regions))
		for _, r := range regions {
			parts = append(parts, fmt.Sprintf("%s (%s)", r, c.unknown[r]))
		}
		out = append(out, "Reserved Instances could not be checked in "+strings.Join(parts, ", ")+
			". If any exist there, list prices overstate compute.")
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
