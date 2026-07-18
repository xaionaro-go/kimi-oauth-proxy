package oauth

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestRefreshBackoffExponential(t *testing.T) {
	// TS-faithful: 2^attempt seconds -> sleeps of 1s/2s (4s is unreachable
	// with 3 attempts but the formula still defines it).
	backoff := refreshBackoffExponential{}
	assert.Equal(t, 1*time.Second, backoff.RefreshBackoff(0))
	assert.Equal(t, 2*time.Second, backoff.RefreshBackoff(1))
	assert.Equal(t, 4*time.Second, backoff.RefreshBackoff(2))
}
