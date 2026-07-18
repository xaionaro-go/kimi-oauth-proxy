// Package proxy implements the loopback HTTP reverse proxy that
// forwards requests to the Kimi Code upstream with a fresh OAuth bearer
// injected.
package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"

	"github.com/facebookincubator/go-belt/tool/logger"

	"github.com/xaionaro-go/kimi-oauth-proxy/pkg/oauth"
)

// TokenProvider resolves a fresh access token per request. The OAuth
// Manager implements it.
type TokenProvider interface {
	EnsureFresh(ctx context.Context, force bool) (string, error)
}

// bearerTokenContextKey carries the resolved bearer token from
// ServeHTTP (where failures can still produce a clean 401/502) into the
// Rewrite callback.
type bearerTokenContextKey struct{}

// ReverseProxy forwards every request to the configured upstream base,
// replacing Authorization with a fresh bearer from the TokenProvider.
type ReverseProxy struct {
	upstreamBase  *url.URL
	tokenProvider TokenProvider
	reverseProxy  *httputil.ReverseProxy
}

// NewReverseProxy parses upstreamBase (an absolute URL whose path is a
// prefix joined with the inbound path, e.g.
// https://api.kimi.com/coding) and returns the proxy handler.
func NewReverseProxy(
	upstreamBase string,
	tokenProvider TokenProvider,
) (*ReverseProxy, error) {
	parsed, err := url.Parse(upstreamBase)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("invalid upstream base URL %q: %w", upstreamBase, err)
	}
	result := &ReverseProxy{
		upstreamBase:  parsed,
		tokenProvider: tokenProvider,
	}
	result.reverseProxy = &httputil.ReverseProxy{
		Rewrite:      result.rewrite,
		ErrorHandler: result.errorHandler,
	}
	return result, nil
}

// ServeHTTP resolves the token first so token failures answer a clean
// JSON error instead of a transport-level 502.
func (p *ReverseProxy) ServeHTTP(
	w http.ResponseWriter,
	r *http.Request,
) {
	ctx := r.Context()
	recorder := &statusRecordingResponseWriter{ResponseWriter: w}
	defer func() {
		// Per-request log: method, path and status only — never headers
		// or tokens.
		logger.Debugf(ctx, "%s %s -> %d", r.Method, r.URL.Path, recorder.Status())
	}()

	// TWO surfaces are deliberately duplicated across THREE sites
	// (pkg/proxy/reverse_proxy.go, pkg/responses/responses_handler.go,
	// pkg/models/models_handler.go): (a) token-failure status mapping
	// (all three), and (b) verbatim-relay header policy — a 3-header
	// allowlist (Content-Type, Retry-After, X-Request-Id), chosen for
	// explicitness over self-maintenance — which applies ONLY to
	// pkg/responses and pkg/models; pkg/proxy keeps httputil's
	// copy-all-minus-hop-by-hop semantics. Keep both in sync; no shared
	// helper, the packages are deliberately independent.
	token, err := p.tokenProvider.EnsureFresh(ctx, false)
	if err != nil {
		var unauthorizedErr oauth.UnauthorizedError
		switch {
		case errors.As(err, &unauthorizedErr):
			// Missing or revoked token: tell the caller how to fix it.
			writeJSONError(ctx, recorder, http.StatusUnauthorized, unauthorizedErr.Reason)
		default:
			logger.Errorf(ctx, "cannot obtain OAuth token: %v", err)
			writeJSONError(ctx, recorder, http.StatusBadGateway,
				fmt.Sprintf("cannot obtain OAuth token: %v", err))
		}
		return
	}
	ctx = context.WithValue(ctx, bearerTokenContextKey{}, token)
	p.reverseProxy.ServeHTTP(recorder, r.WithContext(ctx))
}

// rewrite points the outbound request at the upstream and replaces the
// credential headers.
func (p *ReverseProxy) rewrite(pr *httputil.ProxyRequest) {
	// SetURL joins the base path with the inbound path, preserves the
	// query, and clears Out.Host (so the inbound Host is not forwarded).
	pr.SetURL(p.upstreamBase)

	token, ok := pr.Out.Context().Value(bearerTokenContextKey{}).(string)
	if !ok {
		// Invariant: Rewrite is reachable only via ServeHTTP, which
		// always injects the token. Rewrite has no error channel, so a
		// violation panics rather than emitting a bare "Bearer " header
		// upstream.
		panic("bearer token missing from proxy request context")
	}
	pr.Out.Header.Set("Authorization", "Bearer "+token)

	// A client console API key must never reach upstream: the upstream
	// validates x-api-key with priority over Authorization and 401s.
	// OAuth rides only in Authorization.
	pr.Out.Header.Del("X-Api-Key")

	// Pin identity encoding: a bare Del would let http.Transport
	// transparently re-add gzip, and the stream must stay verbatim.
	pr.Out.Header.Set("Accept-Encoding", "identity")

	// Deliberately no SetXForwarded: client topology is not the
	// upstream's business.
}

// errorHandler answers 502 JSON when the upstream cannot be reached or
// fails mid-request.
func (p *ReverseProxy) errorHandler(
	w http.ResponseWriter,
	r *http.Request,
	err error,
) {
	logger.Errorf(r.Context(), "upstream request failed: %v", err)
	writeJSONError(r.Context(), w, http.StatusBadGateway,
		fmt.Sprintf("upstream request failed: %v", err))
}

func writeJSONError(
	ctx context.Context,
	w http.ResponseWriter,
	status int,
	message string,
) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(map[string]string{"error": message}); err != nil {
		logger.Errorf(ctx, "cannot write proxy error response: %v", err)
	}
}
