// kimi-oauth-proxy is a loopback HTTP proxy that lets OAuth-only
// clients talk to the Kimi Code API: it forwards requests to
// https://api.kimi.com/coding with a fresh OAuth access token injected,
// refreshing the token through the same on-disk state and cross-process
// lock as the `kimi` CLI.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/facebookincubator/go-belt/tool/logger"
	"github.com/facebookincubator/go-belt/tool/logger/implementation/stdlib"
	"github.com/facebookincubator/go-belt/tool/logger/types"
	"github.com/xaionaro-go/observability"

	"github.com/xaionaro-go/kimi-oauth-proxy/pkg/models"
	"github.com/xaionaro-go/kimi-oauth-proxy/pkg/oauth"
	"github.com/xaionaro-go/kimi-oauth-proxy/pkg/proxy"
	"github.com/xaionaro-go/kimi-oauth-proxy/pkg/responses"
)

const (
	defaultPort         = 8463
	defaultUpstreamBase = "https://api.kimi.com/coding"
	defaultOAuthHost    = "https://auth.kimi.com"

	// readHeaderTimeout is the only server timeout set: ReadTimeout,
	// WriteTimeout and IdleTimeout must stay zero because any
	// WriteTimeout kills long SSE streams.
	readHeaderTimeout = 30 * time.Second

	// shutdownGracePeriod bounds the graceful shutdown: in-flight SSE
	// is cut at the deadline.
	shutdownGracePeriod = 10 * time.Second
)

// resolveKimiCodeHome returns $KIMI_CODE_HOME, defaulting to
// ~/.kimi-code.
func resolveKimiCodeHome() (string, error) {
	if home := os.Getenv("KIMI_CODE_HOME"); home != "" {
		return home, nil
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot determine the user home directory: %w", err)
	}
	return filepath.Join(userHome, ".kimi-code"), nil
}

// resolveOAuthHost mirrors the TS client: KIMI_CODE_OAUTH_HOST, then
// KIMI_OAUTH_HOST, then the default.
func resolveOAuthHost() string {
	if host := os.Getenv("KIMI_CODE_OAUTH_HOST"); host != "" {
		return host
	}
	if host := os.Getenv("KIMI_OAUTH_HOST"); host != "" {
		return host
	}
	return defaultOAuthHost
}

// buildRevision returns the VCS revision stamped into the binary (the
// systemd service ExecStarts the repo-root build, and this line is the
// binding between the deployed artifact and the source it was built
// from).
func buildRevision() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown-revision"
	}
	revision := "unknown-revision"
	modified := false
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			revision = setting.Value
		case "vcs.modified":
			modified = setting.Value == "true"
		}
	}
	if modified {
		revision += " (modified)"
	}
	return revision
}

func buildManager(
	kimiCodeHome string,
	oauthHost string,
) (*oauth.Manager, *oauth.FileTokenStorage, error) {
	storage := oauth.NewFileTokenStorage(filepath.Join(kimiCodeHome, "credentials"))
	refresher, err := oauth.NewRefreshClient(oauthHost)
	if err != nil {
		return nil, nil, err
	}
	var lockOpts oauth.RefreshLockOptions
	if os.Getenv("KIMI_DISABLE_OAUTH_LOCK") == "1" {
		// TS parity: the exact value "1" disables the cross-process lock.
		lockOpts = append(lockOpts, oauth.WithRefreshLockDisabled())
	}
	lock := oauth.NewRefreshLock(filepath.Join(kimiCodeHome, "oauth", oauth.ProviderName), lockOpts...)
	return oauth.NewManager(storage, refresher, lock), storage, nil
}

func main() {
	port := flag.Int("port", defaultPort, "loopback port to listen on")
	refreshNow := flag.Bool("refresh-now", false,
		"force one token rotation under the cross-process lock, print the resulting expiry, and exit")
	flag.Parse()

	ctx := logger.CtxWithLogger(context.Background(),
		stdlib.New(log.Default(), types.LevelDebug))

	kimiCodeHome, err := resolveKimiCodeHome()
	if err != nil {
		logger.Fatalf(ctx, "%v", err)
	}
	manager, storage, err := buildManager(kimiCodeHome, resolveOAuthHost())
	if err != nil {
		logger.Fatalf(ctx, "%v", err)
	}

	if *refreshNow {
		if _, err := manager.EnsureFresh(ctx, true); err != nil {
			logger.Fatalf(ctx, "forced token refresh failed: %v", err)
		}
		stored, err := storage.Load(ctx, oauth.ProviderName)
		if err != nil {
			logger.Fatalf(ctx, "cannot reload the refreshed token: %v", err)
		}
		if stored == nil {
			logger.Fatalf(ctx, "forced token refresh succeeded but no token is stored")
		}
		fmt.Printf("token refreshed; expires at %s (in %d seconds)\n",
			time.Unix(stored.ExpiresAt, 0).Format(time.RFC3339),
			stored.ExpiresAt-time.Now().Unix())
		return
	}

	proxyHandler, err := proxy.NewReverseProxy(defaultUpstreamBase, manager)
	if err != nil {
		logger.Fatalf(ctx, "%v", err)
	}
	// codex-cli speaks only wire_api=responses and the upstream has no
	// /responses (404): the shim translates that one route; everything
	// else keeps the verbatim reverse proxy.
	responsesHandler, err := responses.NewHandler(defaultUpstreamBase+"/v1/chat/completions", manager)
	if err != nil {
		logger.Fatalf(ctx, "%v", err)
	}
	// codex also fetches GET /v1/models?client_version=... and decodes
	// {"models":[ModelInfo]}; the upstream answers {"data":[...]}, which
	// fails that decode. Only the client_version-carrying requests are
	// translated; everything else relays verbatim.
	modelsHandler, err := models.NewHandler(defaultUpstreamBase+"/v1/models", manager, proxyHandler)
	if err != nil {
		logger.Fatalf(ctx, "%v", err)
	}
	mux := http.NewServeMux()
	mux.Handle("POST /v1/responses", responsesHandler)
	mux.Handle("GET /v1/models", modelsHandler)
	mux.Handle("/", proxyHandler)
	server := &http.Server{
		Addr:              fmt.Sprintf("127.0.0.1:%d", *port),
		Handler:           mux,
		ReadHeaderTimeout: readHeaderTimeout,
	}

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Request contexts must carry the logger but not the signal
	// cancellation: a cancelled parent would abort in-flight SSE at
	// signal time instead of after the grace drain.
	server.BaseContext = func(net.Listener) context.Context {
		return context.WithoutCancel(ctx)
	}
	shutdownDone := make(chan struct{})
	observability.Go(ctx, func(ctx context.Context) {
		defer close(shutdownDone)
		<-ctx.Done()
		// The shutdown ctx must derive from a non-cancelled parent, not
		// from the just-cancelled signal ctx: otherwise Shutdown would
		// return context.Canceled immediately and in-flight SSE would
		// be cut with zero grace.
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGracePeriod)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			logger.Errorf(ctx, "graceful shutdown failed: %v", err)
			return
		}
		logger.Infof(ctx, "shutdown complete")
	})

	logger.Infof(ctx, "listening on http://%s, upstream %s (build %s)", server.Addr, defaultUpstreamBase, buildRevision())
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Fatalf(ctx, "server failed: %v", err)
	}
	// ListenAndServe returns as soon as the listeners close; wait for
	// the watcher to finish draining in-flight requests before exiting.
	<-shutdownDone
}
