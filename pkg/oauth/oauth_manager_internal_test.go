package oauth

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Refresh threshold mirrors the TS client: max(300, expires_in*0.5) seconds.
func TestRefreshThresholdBoundaries(t *testing.T) {
	assert.Equal(t, int64(300), refreshThreshold(0))
	assert.Equal(t, int64(300), refreshThreshold(600))
	assert.Equal(t, int64(450), refreshThreshold(900))
	assert.Equal(t, int64(1800), refreshThreshold(3600))
}

func TestShouldRefreshToken(t *testing.T) {
	const now = int64(1_000_000)

	// expires_at == 0 means "no known expiry" (e.g. a tombstone): never refresh.
	assert.False(t, shouldRefreshToken(TokenInfo{ExpiresAt: 0, ExpiresIn: 0}, false, now))

	// expires_in=900 -> threshold 450: refresh only when remaining < 450.
	assert.False(t, shouldRefreshToken(TokenInfo{ExpiresAt: now + 451, ExpiresIn: 900}, false, now))
	assert.False(t, shouldRefreshToken(TokenInfo{ExpiresAt: now + 450, ExpiresIn: 900}, false, now))
	assert.True(t, shouldRefreshToken(TokenInfo{ExpiresAt: now + 449, ExpiresIn: 900}, false, now))

	// expires_in=600 -> threshold 300 (the floor).
	assert.False(t, shouldRefreshToken(TokenInfo{ExpiresAt: now + 300, ExpiresIn: 600}, false, now))
	assert.True(t, shouldRefreshToken(TokenInfo{ExpiresAt: now + 299, ExpiresIn: 600}, false, now))

	// expires_in=3600 -> threshold 1800.
	assert.False(t, shouldRefreshToken(TokenInfo{ExpiresAt: now + 1800, ExpiresIn: 3600}, false, now))
	assert.True(t, shouldRefreshToken(TokenInfo{ExpiresAt: now + 1799, ExpiresIn: 3600}, false, now))

	// force always refreshes, even with a fresh token and with expires_at == 0.
	assert.True(t, shouldRefreshToken(TokenInfo{ExpiresAt: now + 100_000, ExpiresIn: 900}, true, now))
	assert.True(t, shouldRefreshToken(TokenInfo{ExpiresAt: 0, ExpiresIn: 0}, true, now))
}
