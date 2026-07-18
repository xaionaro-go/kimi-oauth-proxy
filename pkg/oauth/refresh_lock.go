package oauth

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/facebookincubator/go-belt/tool/logger"
	"github.com/xaionaro-go/observability"
)

const (
	defaultLockStaleAge          = 5 * time.Second
	defaultLockPollInterval      = 500 * time.Millisecond
	defaultLockAcquireBudget     = 120 * time.Second
	defaultLockHeartbeatInterval = 2 * time.Second
)

// RefreshLock is a cross-process mutex compatible with proper-lockfile:
// the lock is the directory "<sentinel>.lock" created with mkdir(2)
// (atomic on POSIX), and the holder signals liveness by refreshing the
// directory mtime (proper-lockfile does the same to implement its stale
// breaking). No flock: flock would not interlock with the TypeScript
// client.
type RefreshLock struct {
	sentinelPath      string
	disabled          bool
	staleAge          time.Duration
	pollInterval      time.Duration
	acquireBudget     time.Duration
	heartbeatInterval time.Duration
}

type refreshLockConfig struct {
	disabled          bool
	staleAge          time.Duration
	pollInterval      time.Duration
	acquireBudget     time.Duration
	heartbeatInterval time.Duration
}

func defaultRefreshLockConfig() refreshLockConfig {
	return refreshLockConfig{
		staleAge:          defaultLockStaleAge,
		pollInterval:      defaultLockPollInterval,
		acquireBudget:     defaultLockAcquireBudget,
		heartbeatInterval: defaultLockHeartbeatInterval,
	}
}

// RefreshLockOption customizes NewRefreshLock.
type RefreshLockOption interface {
	apply(*refreshLockConfig)
}

// RefreshLockOptions is a list of RefreshLockOption.
type RefreshLockOptions []RefreshLockOption

func (opts RefreshLockOptions) config() refreshLockConfig {
	cfg := defaultRefreshLockConfig()
	for _, opt := range opts {
		opt.apply(&cfg)
	}
	return cfg
}

type optionLockStaleAge time.Duration

func (o optionLockStaleAge) apply(c *refreshLockConfig) { c.staleAge = time.Duration(o) }

type optionLockDisabled struct{}

func (optionLockDisabled) apply(c *refreshLockConfig) { c.disabled = true }

// WithRefreshLockDisabled turns the lock into a no-op (TS parity with
// KIMI_DISABLE_OAUTH_LOCK=1): acquisition succeeds immediately with no
// sentinel, no .lock directory and no other filesystem touch.
func WithRefreshLockDisabled() RefreshLockOption {
	return optionLockDisabled{}
}

// WithRefreshLockStaleAge overrides how old a lock directory mtime must
// be before the lock is considered abandoned and broken.
func WithRefreshLockStaleAge(d time.Duration) RefreshLockOption {
	return optionLockStaleAge(d)
}

type optionLockPollInterval time.Duration

func (o optionLockPollInterval) apply(c *refreshLockConfig) { c.pollInterval = time.Duration(o) }

// WithRefreshLockPollInterval overrides the wait between acquisition
// attempts while a fresh lock is held by a peer.
func WithRefreshLockPollInterval(d time.Duration) RefreshLockOption {
	return optionLockPollInterval(d)
}

type optionLockAcquireBudget time.Duration

func (o optionLockAcquireBudget) apply(c *refreshLockConfig) { c.acquireBudget = time.Duration(o) }

// WithRefreshLockAcquireBudget overrides the total wall-clock budget
// for acquiring the lock.
func WithRefreshLockAcquireBudget(d time.Duration) RefreshLockOption {
	return optionLockAcquireBudget(d)
}

type optionLockHeartbeatInterval time.Duration

func (o optionLockHeartbeatInterval) apply(c *refreshLockConfig) {
	c.heartbeatInterval = time.Duration(o)
}

// WithRefreshLockHeartbeatInterval overrides how often the holder
// refreshes the lock directory mtime.
func WithRefreshLockHeartbeatInterval(d time.Duration) RefreshLockOption {
	return optionLockHeartbeatInterval(d)
}

// NewRefreshLock returns the proper-lockfile-compatible lock guarding
// the refresh critical section. sentinelPath is the path the lock is
// taken against (it is created if missing, like proper-lockfile
// requires); the lock directory is "<sentinelPath>.lock".
func NewRefreshLock(
	sentinelPath string,
	opts ...RefreshLockOption,
) *RefreshLock {
	cfg := RefreshLockOptions(opts).config()
	return &RefreshLock{
		sentinelPath:      sentinelPath,
		disabled:          cfg.disabled,
		staleAge:          cfg.staleAge,
		pollInterval:      cfg.pollInterval,
		acquireBudget:     cfg.acquireBudget,
		heartbeatInterval: cfg.heartbeatInterval,
	}
}

// RefreshLockHandle represents a held lock. Release it exactly through
// Release; the heartbeat stops before the directory is removed so no
// peer can observe a fresh-but-abandoned lock. A noop handle comes from
// a disabled lock and owns nothing.
type RefreshLockHandle struct {
	lockDir   string
	cancel    context.CancelFunc
	heartbeat *sync.WaitGroup
	noop      bool
}

// Acquire takes the lock, waiting up to the acquisition budget. A lock
// directory whose mtime is older than the stale age is considered
// abandoned (its holder died without releasing) and is broken.
func (l *RefreshLock) Acquire(ctx context.Context) (*RefreshLockHandle, error) {
	if l.disabled {
		return &RefreshLockHandle{noop: true}, nil
	}
	if err := l.ensureSentinel(); err != nil {
		return nil, err
	}

	lockDir := l.sentinelPath + ".lock"
	deadline := time.Now().Add(l.acquireBudget)
	for {
		err := os.Mkdir(lockDir, 0o700)
		switch {
		case err == nil:
			return l.newHeldHandle(ctx, lockDir), nil
		case errors.Is(err, fs.ErrExist):
			// Held (or abandoned) by a peer: fall through to the stale check.
		default:
			return nil, fmt.Errorf("cannot create lock directory %q: %w", lockDir, err)
		}

		info, statErr := os.Stat(lockDir)
		switch {
		case errors.Is(statErr, fs.ErrNotExist):
			// The holder released between our Mkdir and Stat: retry now.
			continue
		case statErr != nil:
			return nil, fmt.Errorf("cannot stat lock directory %q: %w", lockDir, statErr)
		}

		if time.Since(info.ModTime()) > l.staleAge {
			// Abandoned lock: break it and retry immediately.
			if err := os.Remove(lockDir); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, fmt.Errorf("cannot break stale lock %q: %w", lockDir, err)
			}
			continue
		}

		if time.Now().After(deadline) {
			return nil, fmt.Errorf("cannot acquire OAuth refresh lock %q within %s", lockDir, l.acquireBudget)
		}
		if err := sleepContext(ctx, l.pollInterval); err != nil {
			return nil, err
		}
	}
}

// ensureSentinel creates the sentinel file proper-lockfile locks
// against (and its parent directory) if missing.
func (l *RefreshLock) ensureSentinel() error {
	if err := os.MkdirAll(filepath.Dir(l.sentinelPath), 0o700); err != nil {
		return fmt.Errorf("cannot create OAuth lock dir for %q: %w", l.sentinelPath, err)
	}
	sentinel, err := os.OpenFile(l.sentinelPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("cannot prepare OAuth refresh lock sentinel %q: %w", l.sentinelPath, err)
	}
	if err := sentinel.Close(); err != nil {
		return fmt.Errorf("cannot close OAuth refresh lock sentinel %q: %w", l.sentinelPath, err)
	}
	return nil
}

// newHeldHandle starts the heartbeat goroutine and returns the handle.
// The heartbeat context is detached from the caller's cancellation
// (context.WithoutCancel) because the lock can outlive the request that
// acquired it; it is stopped by Release.
func (l *RefreshLock) newHeldHandle(
	ctx context.Context,
	lockDir string,
) *RefreshLockHandle {
	heartbeatCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	handle := &RefreshLockHandle{
		lockDir:   lockDir,
		cancel:    cancel,
		heartbeat: &sync.WaitGroup{},
	}
	handle.heartbeat.Add(1)
	observability.Go(heartbeatCtx, func(ctx context.Context) {
		defer handle.heartbeat.Done()
		ticker := time.NewTicker(l.heartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				if err := os.Chtimes(lockDir, now, now); err != nil {
					// Most likely a peer broke the lock; the refresh
					// critical section is short, so keep heartbeating
					// rather than aborting mid-flight.
					logger.Warnf(ctx, "cannot refresh lock %q mtime: %v", lockDir, err)
				}
			}
		}
	})
	return handle
}

// Release stops the heartbeat and removes the lock directory. A missing
// directory (a peer broke the lock while we held it) is not an error.
// A noop handle (disabled lock) owns nothing and releases to nil.
func (h *RefreshLockHandle) Release(ctx context.Context) error {
	if h.noop {
		return nil
	}
	logger.Tracef(ctx, "RefreshLockHandle.Release")
	h.cancel()
	h.heartbeat.Wait()
	if err := os.Remove(h.lockDir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("cannot remove lock directory %q: %w", h.lockDir, err)
	}
	return nil
}
