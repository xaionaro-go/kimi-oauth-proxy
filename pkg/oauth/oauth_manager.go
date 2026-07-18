package oauth

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/facebookincubator/go-belt/tool/logger"
)

const (
	// ProviderName is the logical OAuth provider name: the credentials
	// file is credentials/<ProviderName>.json and the refresh lock
	// sentinel is oauth/<ProviderName>, both under KIMI_CODE_HOME.
	ProviderName = "kimi-code"

	// minRefreshThresholdSeconds is the floor of the refresh window:
	// a token is refreshed once it has less than this many seconds left.
	minRefreshThresholdSeconds int64 = 300
	// refreshThresholdDivisor expresses the TS ratio of 0.5: the refresh
	// window grows to half the token's total lifetime when that exceeds
	// the floor.
	refreshThresholdDivisor int64 = 2

	// unauthorizedRecoverySleep is how long to wait before re-reading
	// storage after a 401/403 from the refresh endpoint, giving a peer
	// process a chance to persist its rotation (mirrors the TS client).
	unauthorizedRecoverySleep = 100 * time.Millisecond

	// revokedMessage tells the user a tombstoned token needs a re-login.
	revokedMessage = "stored OAuth token for %q was rejected; run `kimi login` to re-authenticate"
)

// refreshThreshold mirrors the TS defaultRefreshThreshold:
// max(300, expires_in*0.5) seconds.
func refreshThreshold(expiresIn int64) int64 {
	if expiresIn > 0 {
		return max(minRefreshThresholdSeconds, expiresIn/refreshThresholdDivisor)
	}
	return minRefreshThresholdSeconds
}

// shouldRefreshToken mirrors the TS shouldRefreshToken: force always
// refreshes; expires_at == 0 (no known expiry) never refreshes;
// otherwise refresh once the remaining lifetime drops below the
// threshold.
func shouldRefreshToken(
	token TokenInfo,
	force bool,
	nowUnix int64,
) bool {
	if force {
		return true
	}
	if token.ExpiresAt == 0 {
		return false
	}
	remaining := token.ExpiresAt - nowUnix
	return remaining < refreshThreshold(token.ExpiresIn)
}

// Refresher performs the refresh_token grant. RefreshClient implements
// it against the real OAuth host.
type Refresher interface {
	Refresh(ctx context.Context, refreshToken string) (TokenInfo, error)
}

// Manager owns the token lifecycle for ProviderName: every EnsureFresh
// re-reads the credentials file (no in-memory caching, so peer
// processes are always observed), classifies it into
// missing/valid/revoked, and refreshes through the cross-process lock
// when the token is inside the refresh window.
type Manager struct {
	storage   *FileTokenStorage
	refresher Refresher
	lock      *RefreshLock

	// mu serializes the whole refresh critical section inside this
	// process (the cross-process lock serializes between processes).
	mu sync.Mutex
}

func NewManager(
	storage *FileTokenStorage,
	refresher Refresher,
	lock *RefreshLock,
) *Manager {
	return &Manager{
		storage:   storage,
		refresher: refresher,
		lock:      lock,
	}
}

func (m *Manager) loadState(ctx context.Context) (TokenState, error) {
	token, err := m.storage.Load(ctx, ProviderName)
	if err != nil {
		return TokenState{}, err
	}
	return classifyToken(token), nil
}

// EnsureFresh returns a valid access token, refreshing it first if it
// is inside the refresh window (or force is set). A missing or
// tombstoned token yields an UnauthorizedError instructing to re-login.
func (m *Manager) EnsureFresh(
	ctx context.Context,
	force bool,
) (_ string, _err error) {
	logger.Tracef(ctx, "EnsureFresh")
	defer func() { logger.Tracef(ctx, "/EnsureFresh: %v", _err) }()

	state, err := m.loadState(ctx)
	if err != nil {
		return "", err
	}
	switch state.Kind {
	case TokenStateMissing:
		return "", UnauthorizedError{Reason: fmt.Sprintf(
			"no OAuth token for %q; run `kimi login` to authenticate", ProviderName)}
	case TokenStateRevoked:
		// A prior 401 (possibly from another process) tombstoned this
		// token; surface as unauthorized so the user re-logins instead
		// of retrying a dead refresh_token.
		return "", UnauthorizedError{Reason: fmt.Sprintf(revokedMessage, ProviderName)}
	case TokenStateValid:
	}
	token := state.Token

	if !shouldRefreshToken(token, force, time.Now().Unix()) {
		return token.AccessToken, nil
	}

	// The critical section: one mutex around everything, with the
	// cross-process lock inside it. Post-acquire we re-read storage: if
	// a peer already rotated the token, short-circuit and return theirs
	// instead of burning an extra refresh.
	m.mu.Lock()
	defer m.mu.Unlock()

	handle, err := m.lock.Acquire(ctx)
	if err != nil {
		return "", err
	}
	defer func() {
		// Release errors after a successful critical section are
		// logged, not propagated: the lock dir may legitimately be gone
		// (broken by a peer) and the token work already succeeded.
		if releaseErr := handle.Release(ctx); releaseErr != nil {
			logger.Warnf(ctx, "cannot release OAuth refresh lock: %v", releaseErr)
		}
	}()

	return m.refreshUnderLock(ctx, force, token)
}

// refreshUnderLock runs the refresh critical section with the
// cross-process lock already held: post-lock re-read, the refresh
// itself, and the persistence of the result. preLock is the token
// snapshot taken before the lock was acquired.
func (m *Manager) refreshUnderLock(
	ctx context.Context,
	force bool,
	preLock TokenInfo,
) (string, error) {
	afterLock, err := m.loadState(ctx)
	if err != nil {
		return "", err
	}
	var active TokenInfo
	switch afterLock.Kind {
	case TokenStateRevoked:
		// A peer tombstoned the file while we waited for the lock.
		return "", UnauthorizedError{Reason: fmt.Sprintf(revokedMessage, ProviderName)}
	case TokenStateMissing:
		// The file disappeared (e.g. logout from another process) while
		// we waited for the lock; fall back to the pre-lock snapshot.
		active = preLock
	case TokenStateValid:
		after := afterLock.Token
		if !shouldRefreshToken(after, force, time.Now().Unix()) {
			return after.AccessToken, nil
		}
		if force && tokenChanged(preLock, after) {
			// A peer rotated the token while we waited for the lock:
			// adopt theirs instead of forcing an extra rotation.
			return after.AccessToken, nil
		}
		active = after
	}

	if active.RefreshToken == "" {
		return "", UnauthorizedError{Reason: fmt.Sprintf(
			"OAuth token for %q has no refresh_token; run `kimi login` to re-authenticate", ProviderName)}
	}

	refreshed, err := m.refresher.Refresh(ctx, active.RefreshToken)
	if err == nil {
		if err := m.storage.Save(ctx, ProviderName, refreshed); err != nil {
			return "", fmt.Errorf("cannot persist refreshed token: %w", err)
		}
		logger.Debugf(ctx, "OAuth token refreshed, expires at %d", refreshed.ExpiresAt)
		return refreshed.AccessToken, nil
	}

	var unauthorizedErr UnauthorizedError
	if errors.As(err, &unauthorizedErr) {
		return m.recoverUnauthorized(ctx, active, err)
	}
	return "", err
}

// recoverUnauthorized handles a 401/403 from the refresh endpoint. It
// means either (a) the refresh_token is genuinely revoked, or (b) a
// peer process rotated it while we were mid-flight and the server
// rejected our now-stale value. Check (b) first: re-read storage, and
// if a peer wrote a different valid refresh_token, treat the 401 as a
// stale-token race and use the rotated value. Otherwise record the
// rejection on disk as a tombstone so a fresh process sees "previously
// logged in, now rejected" instead of re-attempting the same dead
// refresh_token.
func (m *Manager) recoverUnauthorized(
	ctx context.Context,
	active TokenInfo,
	refreshErr error,
) (string, error) {
	if err := sleepContext(ctx, unauthorizedRecoverySleep); err != nil {
		return "", err
	}
	recovery, err := m.loadState(ctx)
	if err != nil {
		return "", err
	}
	if recovery.Kind == TokenStateValid && recovery.Token.RefreshToken != active.RefreshToken {
		logger.Debugf(ctx, "a peer rotated the refresh_token mid-flight; adopting it")
		return recovery.Token.AccessToken, nil
	}
	if saveErr := m.storage.Save(ctx, ProviderName, revokedTombstone(active)); saveErr != nil {
		return "", errors.Join(
			fmt.Errorf("cannot persist revoked tombstone: %w", saveErr), refreshErr)
	}
	return "", refreshErr
}

// tokenChanged reports whether any load-bearing field differs, i.e.
// whether a peer wrote a new token while we waited for the lock.
func tokenChanged(before TokenInfo, after TokenInfo) bool {
	return before.RefreshToken != after.RefreshToken ||
		before.AccessToken != after.AccessToken ||
		before.ExpiresAt != after.ExpiresAt ||
		before.ExpiresIn != after.ExpiresIn
}
