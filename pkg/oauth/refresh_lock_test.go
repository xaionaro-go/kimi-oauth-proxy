package oauth

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func lockPaths(t *testing.T) (string, string) {
	t.Helper()
	sentinel := filepath.Join(t.TempDir(), "oauth", "kimi-code")
	return sentinel, sentinel + ".lock"
}

func fastTestLock(sentinel string, opts ...RefreshLockOption) *RefreshLock {
	return NewRefreshLock(sentinel, append([]RefreshLockOption{
		WithRefreshLockPollInterval(10 * time.Millisecond),
	}, opts...)...)
}

func TestRefreshLockAcquireRelease(t *testing.T) {
	ctx := context.Background()
	sentinel, lockDir := lockPaths(t)
	lock := fastTestLock(sentinel)

	handle, err := lock.Acquire(ctx)
	require.NoError(t, err)

	// The sentinel file and the lock directory exist while held.
	_, err = os.Stat(sentinel)
	require.NoError(t, err)
	_, err = os.Stat(lockDir)
	require.NoError(t, err)

	require.NoError(t, handle.Release(ctx))
	_, err = os.Stat(lockDir)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestRefreshLockBreaksStaleLock(t *testing.T) {
	ctx := context.Background()
	sentinel, lockDir := lockPaths(t)
	lock := fastTestLock(sentinel)

	// Pre-create a lock directory abandoned 10s ago (older than the 5s
	// stale window): the next acquirer must break it instead of waiting.
	require.NoError(t, os.MkdirAll(lockDir, 0o700))
	stale := time.Now().Add(-10 * time.Second)
	require.NoError(t, os.Chtimes(lockDir, stale, stale))

	acquired := make(chan error, 1)
	go func() {
		handle, err := lock.Acquire(ctx)
		if err == nil {
			err = handle.Release(ctx)
		}
		acquired <- err
	}()

	select {
	case err := <-acquired:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("acquire did not break the stale lock")
	}
}

func TestRefreshLockRespectsFreshLockAndBudget(t *testing.T) {
	ctx := context.Background()
	sentinel, lockDir := lockPaths(t)
	lock := fastTestLock(sentinel,
		WithRefreshLockAcquireBudget(200*time.Millisecond),
	)

	// A lock directory with a current mtime is fresh: it must not be
	// broken, and acquisition must fail once the budget expires.
	require.NoError(t, os.MkdirAll(lockDir, 0o700))

	start := time.Now()
	_, err := lock.Acquire(ctx)
	require.Error(t, err)
	assert.GreaterOrEqual(t, time.Since(start), 200*time.Millisecond)

	_, statErr := os.Stat(lockDir)
	require.NoError(t, statErr)
}

func TestRefreshLockHeartbeatKeepsLockFresh(t *testing.T) {
	ctx := context.Background()
	sentinel, lockDir := lockPaths(t)
	lock := fastTestLock(sentinel,
		WithRefreshLockHeartbeatInterval(time.Second),
	)

	handle, err := lock.Acquire(ctx)
	require.NoError(t, err)
	defer func() { require.NoError(t, handle.Release(ctx)) }()

	// Hold the lock longer than the 5s stale window; the heartbeat must
	// keep the directory mtime young the whole time.
	time.Sleep(5500 * time.Millisecond)
	info, err := os.Stat(lockDir)
	require.NoError(t, err)
	assert.Less(t, time.Since(info.ModTime()), 5*time.Second,
		"heartbeat did not keep the lock mtime fresh")
}

func TestRefreshLockReleaseIgnoresMissingDir(t *testing.T) {
	ctx := context.Background()
	sentinel, lockDir := lockPaths(t)
	lock := fastTestLock(sentinel)

	handle, err := lock.Acquire(ctx)
	require.NoError(t, err)

	// A peer broke the lock while we held it: release must still succeed.
	require.NoError(t, os.Remove(lockDir))
	require.NoError(t, handle.Release(ctx))
}
