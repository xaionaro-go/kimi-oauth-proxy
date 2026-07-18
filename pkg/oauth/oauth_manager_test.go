package oauth

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type managerFixture struct {
	Storage    *FileTokenStorage
	Lock       *RefreshLock
	TokenPath  string
	Sentinel   string
	OAuthCalls *atomic.Int32
	Server     *httptest.Server
}

// newManagerFixture wires a Manager against a temp KIMI_CODE_HOME and a
// fake OAuth server. The handler serves POST /api/oauth/token.
func newManagerFixture(t *testing.T, handler http.HandlerFunc) *managerFixture {
	t.Helper()
	home := t.TempDir()
	calls := &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		handler(w, r)
	}))
	t.Cleanup(srv.Close)

	sentinel := filepath.Join(home, "oauth", ProviderName)
	return &managerFixture{
		Storage: NewFileTokenStorage(filepath.Join(home, "credentials")),
		Lock: NewRefreshLock(sentinel,
			WithRefreshLockPollInterval(10*time.Millisecond),
		),
		TokenPath:  filepath.Join(home, "credentials", ProviderName+".json"),
		Sentinel:   sentinel,
		OAuthCalls: calls,
		Server:     srv,
	}
}

func (f *managerFixture) Manager(t *testing.T) *Manager {
	t.Helper()
	refresher, err := NewRefreshClient(f.Server.URL,
		WithRefreshClientBackoff(zeroRefreshBackoff{}),
	)
	require.NoError(t, err)
	return NewManager(f.Storage, refresher, f.Lock)
}

func (f *managerFixture) WriteToken(t *testing.T, token TokenInfo) {
	t.Helper()
	require.NoError(t, f.Storage.Save(context.Background(), ProviderName, token))
}

func (f *managerFixture) ReadToken(t *testing.T) *TokenInfo {
	t.Helper()
	token, err := f.Storage.Load(context.Background(), ProviderName)
	require.NoError(t, err)
	return token
}

func staleToken() TokenInfo {
	return TokenInfo{
		AccessToken:  "fake-stale-access-token",
		RefreshToken: "fake-stale-refresh-token",
		ExpiresAt:    time.Now().Unix() + 100, // < threshold 450 for expires_in=900
		Scope:        "kimi-code",
		TokenType:    "Bearer",
		ExpiresIn:    900,
	}
}

func freshToken() TokenInfo {
	return TokenInfo{
		AccessToken:  "fake-fresh-access-token",
		RefreshToken: "fake-fresh-refresh-token",
		ExpiresAt:    time.Now().Unix() + 3600,
		Scope:        "kimi-code",
		TokenType:    "Bearer",
		ExpiresIn:    900,
	}
}

func TestManagerReturnsFreshTokenWithoutRefresh(t *testing.T) {
	fixture := newManagerFixture(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("OAuth server must not be called for a fresh token")
	})
	fixture.WriteToken(t, freshToken())

	accessToken, err := fixture.Manager(t).EnsureFresh(context.Background(), false)
	require.NoError(t, err)
	assert.Equal(t, "fake-fresh-access-token", accessToken)
	assert.Equal(t, int32(0), fixture.OAuthCalls.Load())
}

func TestManagerRefreshesStaleToken(t *testing.T) {
	fixture := newManagerFixture(t, func(w http.ResponseWriter, r *http.Request) {
		validTokenResponse(w)
	})
	fixture.WriteToken(t, staleToken())

	accessToken, err := fixture.Manager(t).EnsureFresh(context.Background(), false)
	require.NoError(t, err)
	assert.Equal(t, "fake-access-token", accessToken)
	assert.Equal(t, int32(1), fixture.OAuthCalls.Load())

	// The rotated token was persisted.
	stored := fixture.ReadToken(t)
	require.NotNil(t, stored)
	assert.Equal(t, "fake-access-token", stored.AccessToken)
	assert.Equal(t, "fake-refresh-token", stored.RefreshToken)
}

func TestManagerForceRefreshesFreshToken(t *testing.T) {
	fixture := newManagerFixture(t, func(w http.ResponseWriter, r *http.Request) {
		validTokenResponse(w)
	})
	fixture.WriteToken(t, freshToken())

	accessToken, err := fixture.Manager(t).EnsureFresh(context.Background(), true)
	require.NoError(t, err)
	assert.Equal(t, "fake-access-token", accessToken)
	assert.Equal(t, int32(1), fixture.OAuthCalls.Load())
}

func TestManagerMissingTokenIsUnauthorized(t *testing.T) {
	fixture := newManagerFixture(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("OAuth server must not be called without a token")
	})

	_, err := fixture.Manager(t).EnsureFresh(context.Background(), false)
	require.Error(t, err)
	assert.ErrorAs(t, err, &UnauthorizedError{})
	assert.Contains(t, err.Error(), "kimi login")
}

func TestManagerRevokedTokenIsUnauthorized(t *testing.T) {
	fixture := newManagerFixture(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("OAuth server must not be called for a tombstoned token")
	})
	fixture.WriteToken(t, revokedTombstone(staleToken()))

	_, err := fixture.Manager(t).EnsureFresh(context.Background(), false)
	require.Error(t, err)
	assert.ErrorAs(t, err, &UnauthorizedError{})
	assert.Contains(t, err.Error(), "kimi login")
}

// A 401 from the refresh endpoint where the on-disk refresh_token
// changed mid-flight means a peer process rotated it: adopt the peer's
// token, do not tombstone.
func TestManagerUnauthorizedRecoveryAdoptsPeerToken(t *testing.T) {
	ctx := context.Background()
	var fixture *managerFixture
	fixture = newManagerFixture(t, func(w http.ResponseWriter, r *http.Request) {
		// The "peer" rotates the token file before we get the 401.
		peerToken := TokenInfo{
			AccessToken:  "fake-peer-access-token",
			RefreshToken: "fake-peer-refresh-token",
			ExpiresAt:    time.Now().Unix() + 3600,
			Scope:        "kimi-code",
			TokenType:    "Bearer",
			ExpiresIn:    900,
		}
		require.NoError(t, fixture.Storage.Save(ctx, ProviderName, peerToken))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":"invalid_grant"}`)
	})
	fixture.WriteToken(t, staleToken())

	accessToken, err := fixture.Manager(t).EnsureFresh(ctx, false)
	require.NoError(t, err)
	assert.Equal(t, "fake-peer-access-token", accessToken)

	// No tombstone: the peer's token stays on disk.
	stored := fixture.ReadToken(t)
	require.NotNil(t, stored)
	assert.Equal(t, "fake-peer-access-token", stored.AccessToken)
	assert.Equal(t, "fake-peer-refresh-token", stored.RefreshToken)
}

// A 401 with an unchanged on-disk refresh_token is a genuine rejection:
// write the tombstone (empty tokens, expires_at=0, scope/token_type
// kept) and surface the auth error.
func TestManagerUnauthorizedRecoveryTombstones(t *testing.T) {
	fixture := newManagerFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":"invalid_grant","error_description":"refresh token expired"}`)
	})
	fixture.WriteToken(t, staleToken())

	_, err := fixture.Manager(t).EnsureFresh(context.Background(), false)
	require.Error(t, err)
	assert.ErrorAs(t, err, &UnauthorizedError{})

	stored := fixture.ReadToken(t)
	require.NotNil(t, stored)
	assert.Equal(t, "", stored.AccessToken)
	assert.Equal(t, "", stored.RefreshToken)
	assert.Equal(t, int64(0), stored.ExpiresAt)
	assert.Equal(t, "kimi-code", stored.Scope)
	assert.Equal(t, "Bearer", stored.TokenType)
}

// If the token file was stale before the lock but a peer refreshed it
// while we waited for the lock, the post-lock re-read short-circuits:
// zero refresh HTTP calls.
func TestManagerPostLockPeerRefreshShortCircuits(t *testing.T) {
	ctx := context.Background()
	fixture := newManagerFixture(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("OAuth server must not be called: peer already refreshed")
	})
	fixture.WriteToken(t, staleToken())

	// Hold the cross-process lock like a peer process would.
	peerLock := NewRefreshLock(fixture.Sentinel,
		WithRefreshLockPollInterval(10*time.Millisecond),
	)
	peerHandle, err := peerLock.Acquire(ctx)
	require.NoError(t, err)

	type result struct {
		accessToken string
		err         error
	}
	resultCh := make(chan result, 1)
	go func() {
		accessToken, err := fixture.Manager(t).EnsureFresh(ctx, false)
		resultCh <- result{accessToken: accessToken, err: err}
	}()

	// Let the manager read the stale file and block on the lock, then
	// rotate the token as the peer and release.
	time.Sleep(200 * time.Millisecond)
	fixture.WriteToken(t, freshToken())
	require.NoError(t, peerHandle.Release(ctx))

	select {
	case res := <-resultCh:
		require.NoError(t, res.err)
		assert.Equal(t, "fake-fresh-access-token", res.accessToken)
	case <-time.After(10 * time.Second):
		t.Fatal("EnsureFresh did not return after the peer released the lock")
	}
	assert.Equal(t, int32(0), fixture.OAuthCalls.Load())
}

// With a disabled lock (TS parity: KIMI_DISABLE_OAUTH_LOCK=1) a forced
// refresh must still rotate, without touching any lock-related
// filesystem state: a fresh foreign .lock dir stays intact, no new
// .lock appears, and no sentinel file is created by us.
func TestManagerForceRefreshWithDisabledLock(t *testing.T) {
	ctx := context.Background()
	fixture := newManagerFixture(t, func(w http.ResponseWriter, r *http.Request) {
		validTokenResponse(w)
	})
	fixture.WriteToken(t, staleToken())

	foreignLockDir := fixture.Sentinel + ".lock"
	require.NoError(t, os.MkdirAll(filepath.Dir(fixture.Sentinel), 0o700))
	require.NoError(t, os.Mkdir(foreignLockDir, 0o700))
	foreignInfo, err := os.Stat(foreignLockDir)
	require.NoError(t, err)

	disabledLock := NewRefreshLock(fixture.Sentinel, WithRefreshLockDisabled())
	refresher, err := NewRefreshClient(fixture.Server.URL,
		WithRefreshClientBackoff(zeroRefreshBackoff{}),
	)
	require.NoError(t, err)
	manager := NewManager(fixture.Storage, refresher, disabledLock)

	accessToken, err := manager.EnsureFresh(ctx, true)
	require.NoError(t, err)
	assert.Equal(t, "fake-access-token", accessToken)
	assert.Equal(t, int32(1), fixture.OAuthCalls.Load())

	// The foreign lock dir is untouched.
	afterInfo, err := os.Stat(foreignLockDir)
	require.NoError(t, err)
	assert.Equal(t, foreignInfo.ModTime(), afterInfo.ModTime())
	// No sentinel file was created by us.
	_, err = os.Stat(fixture.Sentinel)
	assert.ErrorIs(t, err, os.ErrNotExist)
}
