package server

import (
	"fmt"
	"strings"
	"sync"

	"github.com/moveinfra/costmap/internal/secrets"
)

// PrefixMem starts the reference of a token that exists in this process only, while it is being checked.
const PrefixMem = "mem:"

// CheckSecrets holds the tokens of running access checks in memory. POST /api/accounts/check parks the token here
// under a random "mem:<hex>" reference for as long as the provider's Check runs, so that a token nobody has decided
// to keep never reaches the keychain or the secrets file, and nothing is left behind when the process dies mid-check.
//
// Wire one value into both sides: Deps.CheckSecrets and the secret function of the token providers,
// upcloud.New(cs.Get).
type CheckSecrets struct {
	mu sync.Mutex
	m  map[string]string
}

// NewCheckSecrets returns an empty holder.
func NewCheckSecrets() *CheckSecrets { return &CheckSecrets{m: map[string]string{}} }

// Get resolves a secret reference: "mem:" references from memory, everything else through secrets.Get. A "mem:"
// reference is never looked up in the secret store. No error text contains a secret value.
func (c *CheckSecrets) Get(ref string) (string, error) {
	if !strings.HasPrefix(ref, PrefixMem) {
		return secrets.Get(ref)
	}
	if c != nil {
		c.mu.Lock()
		v, ok := c.m[ref]
		c.mu.Unlock()
		if ok {
			return v, nil
		}
	}
	return "", fmt.Errorf("secrets: the token of this access check is no longer held: %w", secrets.ErrNotFound)
}

// park holds token under a new reference and returns the reference.
func (c *CheckSecrets) park(token string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]string{}
	}
	for {
		ref := PrefixMem + randomHex(16)
		if _, taken := c.m[ref]; !taken {
			c.m[ref] = token
			return ref
		}
	}
}

// drop forgets the token held under ref.
func (c *CheckSecrets) drop(ref string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.m, ref)
}

// held reports how many tokens are parked right now.
func (c *CheckSecrets) held() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.m)
}
