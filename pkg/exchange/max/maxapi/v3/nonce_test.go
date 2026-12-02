package v3

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestGetNonce_UniqueAcrossClients(t *testing.T) {
	const apiKey = "test-get-nonce-unique-across-clients" // #nosec G101 -- not a credential

	// two clients with the same key, like a spot and a margin session
	a, b := NewClient(), NewClient()

	const n = 200
	nonces := make(chan int64, 2*n)

	var wg sync.WaitGroup
	for _, c := range []*Client{a, b} {
		wg.Add(1)
		go func(c *Client) {
			defer wg.Done()
			for i := 0; i < n; i++ {
				nonces <- c.GetNonce(apiKey)
			}
		}(c)
	}
	wg.Wait()
	close(nonces)

	seen := make(map[int64]struct{}, 2*n)
	for nonce := range nonces {
		_, dup := seen[nonce]
		assert.False(t, dup, "nonce %d issued twice", nonce)
		seen[nonce] = struct{}{}
	}
	assert.Len(t, seen, 2*n)
}

func TestGetNonce_IncreasesPerKey(t *testing.T) {
	c := NewClient()
	first := c.GetNonce("test-get-nonce-increases-per-key")
	second := c.GetNonce("test-get-nonce-increases-per-key")
	assert.Greater(t, second, first)

	// another key is tracked independently and starts from the clock again
	other := c.GetNonce("test-get-nonce-another-key")
	assert.LessOrEqual(t, other, second)
}
