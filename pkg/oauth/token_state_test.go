package oauth

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClassifyTokenMissing(t *testing.T) {
	state := classifyToken(nil)
	assert.Equal(t, TokenStateMissing, state.Kind)
}

func TestClassifyTokenValid(t *testing.T) {
	token := &TokenInfo{
		AccessToken:  "fake-access-token",
		RefreshToken: "fake-refresh-token",
		ExpiresAt:    123,
		Scope:        "kimi-code",
		TokenType:    "Bearer",
		ExpiresIn:    900,
	}
	state := classifyToken(token)
	require.Equal(t, TokenStateValid, state.Kind)
	assert.Equal(t, *token, state.Token)
}

func TestClassifyTokenRevoked(t *testing.T) {
	// A tombstone has an empty access_token: the file is present but the
	// previous refresh_token was rejected upstream.
	state := classifyToken(&TokenInfo{
		AccessToken:  "",
		RefreshToken: "",
		ExpiresAt:    0,
		Scope:        "kimi-code",
		TokenType:    "Bearer",
		ExpiresIn:    0,
	})
	assert.Equal(t, TokenStateRevoked, state.Kind)
}

func TestRevokedTombstone(t *testing.T) {
	prior := TokenInfo{
		AccessToken:  "fake-access-token",
		RefreshToken: "fake-refresh-token",
		ExpiresAt:    123,
		Scope:        "kimi-code",
		TokenType:    "Bearer",
		ExpiresIn:    900,
	}
	tombstone := revokedTombstone(prior)
	assert.Equal(t, "", tombstone.AccessToken)
	assert.Equal(t, "", tombstone.RefreshToken)
	assert.Equal(t, int64(0), tombstone.ExpiresAt)
	assert.Equal(t, int64(0), tombstone.ExpiresIn)
	// scope/token_type survive so peers can tell "was logged in, now
	// rejected" apart from "never logged in".
	assert.Equal(t, "kimi-code", tombstone.Scope)
	assert.Equal(t, "Bearer", tombstone.TokenType)
}
