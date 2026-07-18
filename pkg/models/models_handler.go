package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"

	"github.com/facebookincubator/go-belt/tool/logger"

	"github.com/xaionaro-go/kimi-oauth-proxy/pkg/oauth"
)

// TokenProvider resolves a fresh access token per request. Declared
// locally so this package does not depend on pkg/proxy (same shape as
// the interfaces in pkg/proxy and pkg/responses; the packages are
// deliberately independent).
type TokenProvider interface {
	EnsureFresh(ctx context.Context, force bool) (string, error)
}

// Handler serves GET /v1/models: requests carrying client_version
// (codex's metadata fetch) get the translated catalog; everything else
// passes to the verbatim relay handler untouched.
type Handler struct {
	upstreamURL   string
	tokenProvider TokenProvider
	relay         http.Handler
	httpClient    *http.Client
	staleWarnOnce sync.Once
}

// NewHandler validates the upstream /v1/models URL and returns the
// handler. relay receives every request the translation does not own.
func NewHandler(
	upstreamModelsURL string,
	tokenProvider TokenProvider,
	relay http.Handler,
) (*Handler, error) {
	parsed, err := url.Parse(upstreamModelsURL)
	if err != nil {
		return nil, fmt.Errorf("cannot parse upstream models URL %q: %w", upstreamModelsURL, err)
	}
	if parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("upstream models URL %q has no scheme or host", upstreamModelsURL)
	}
	return &Handler{
		upstreamURL:   upstreamModelsURL,
		tokenProvider: tokenProvider,
		relay:         relay,
		httpClient:    &http.Client{},
	}, nil
}

func (h *Handler) ServeHTTP(
	w http.ResponseWriter,
	r *http.Request,
) {
	// Only codex's metadata fetch (which always carries client_version)
	// is translated; any other caller keeps the verbatim upstream shape.
	if !r.URL.Query().Has("client_version") {
		h.relay.ServeHTTP(w, r)
		return
	}

	ctx := r.Context()

	// A client_version differing from the pinned codex version may mean
	// the vendored base instructions are stale: warn once per process,
	// including the observed value.
	if version := r.URL.Query().Get("client_version"); version != pinnedCodexVersion {
		h.staleWarnOnce.Do(func() {
			logger.Warnf(ctx, "client_version %q differs from the pinned codex version %s; the vendored base instructions may be stale", version, pinnedCodexVersion)
		})
	}

	// TWO surfaces are deliberately duplicated across THREE sites
	// (pkg/proxy/reverse_proxy.go, pkg/responses/responses_handler.go,
	// pkg/models/models_handler.go): (a) token-failure status mapping
	// (all three), and (b) verbatim-relay header policy — a 3-header
	// allowlist (Content-Type, Retry-After, X-Request-Id), chosen for
	// explicitness over self-maintenance — which applies ONLY to
	// pkg/responses and pkg/models; pkg/proxy keeps httputil's
	// copy-all-minus-hop-by-hop semantics. Keep both in sync; no shared
	// helper, the packages are deliberately independent.
	token, err := h.tokenProvider.EnsureFresh(ctx, false)
	if err != nil {
		var unauthorizedErr oauth.UnauthorizedError
		switch {
		case errors.As(err, &unauthorizedErr):
			writeJSONError(ctx, r, w, http.StatusUnauthorized, unauthorizedErr.Reason)
		default:
			logger.Errorf(ctx, "cannot obtain OAuth token: %v", err)
			writeJSONError(ctx, r, w, http.StatusBadGateway, fmt.Sprintf("cannot obtain OAuth token: %v", err))
		}
		return
	}

	upstreamURL := h.upstreamURL
	if r.URL.RawQuery != "" {
		upstreamURL += "?" + r.URL.RawQuery
	}
	upstreamReq, err := http.NewRequestWithContext(ctx, http.MethodGet, upstreamURL, nil)
	if err != nil {
		writeJSONError(ctx, r, w, http.StatusInternalServerError, fmt.Sprintf("cannot build upstream request: %v", err))
		return
	}
	upstreamReq.Header.Set("Authorization", "Bearer "+token)
	upstreamReq.Header.Set("Accept", "application/json")
	// Pin identity encoding: the verbatim-relay paths below must pass
	// the body through byte-exactly.
	upstreamReq.Header.Set("Accept-Encoding", "identity")

	upstreamResp, err := h.httpClient.Do(upstreamReq)
	if err != nil {
		logger.Errorf(ctx, "upstream models request failed: %v", err)
		writeJSONError(ctx, r, w, http.StatusBadGateway, fmt.Sprintf("upstream models request failed: %v", err))
		return
	}
	defer upstreamResp.Body.Close()

	body, err := io.ReadAll(upstreamResp.Body)
	if err != nil {
		logger.Errorf(ctx, "cannot read upstream models body: %v", err)
		writeJSONError(ctx, r, w, http.StatusBadGateway, fmt.Sprintf("cannot read upstream models body: %v", err))
		return
	}

	// A non-2xx relays status, headers and body verbatim.
	if upstreamResp.StatusCode < 200 || upstreamResp.StatusCode >= 300 {
		h.relayVerbatim(ctx, r, w, upstreamResp, body)
		return
	}

	var upstream UpstreamModelsResponse
	if err := json.Unmarshal(body, &upstream); err != nil {
		logger.Warnf(ctx, "undecodable upstream models body, relaying verbatim: %v", err)
		h.relayVerbatim(ctx, r, w, upstreamResp, body)
		return
	}
	translated, err := TranslateModels(upstream)
	if err != nil {
		logger.Warnf(ctx, "invalid upstream models catalog, relaying verbatim: %v", err)
		h.relayVerbatim(ctx, r, w, upstreamResp, body)
		return
	}

	payload, err := json.Marshal(translated)
	if err != nil {
		writeJSONError(ctx, r, w, http.StatusInternalServerError, fmt.Sprintf("cannot encode models catalog: %v", err))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(payload); err != nil {
		logger.Errorf(ctx, "cannot write models response: %v", err)
	}
	logger.Debugf(ctx, "%s %s -> %d (%d models translated)", r.Method, r.URL.Path, http.StatusOK, len(translated.Models))
}

// relayVerbatim passes the upstream response through byte-exactly,
// keeping the headers codex reads (Content-Type, Retry-After,
// X-Request-Id), and logs the single per-request status line for this
// exit.
func (h *Handler) relayVerbatim(
	ctx context.Context,
	r *http.Request,
	w http.ResponseWriter,
	upstreamResp *http.Response,
	body []byte,
) {
	if contentType := upstreamResp.Header.Get("Content-Type"); contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	if retryAfter := upstreamResp.Header.Get("Retry-After"); retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	if requestID := upstreamResp.Header.Get("X-Request-Id"); requestID != "" {
		w.Header().Set("X-Request-Id", requestID)
	}
	w.WriteHeader(upstreamResp.StatusCode)
	if _, err := w.Write(body); err != nil {
		logger.Errorf(ctx, "cannot relay upstream models body: %v", err)
	}
	logger.Debugf(ctx, "%s %s -> %d (relayed verbatim)", r.Method, r.URL.Path, upstreamResp.StatusCode)
}

// writeJSONError answers a JSON error and logs the single per-request
// status line for this exit (mirroring the pkg/responses mechanism).
func writeJSONError(
	ctx context.Context,
	r *http.Request,
	w http.ResponseWriter,
	status int,
	message string,
) {
	logger.Debugf(ctx, "%s %s -> %d", r.Method, r.URL.Path, status)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(map[string]string{"error": message}); err != nil {
		logger.Errorf(ctx, "cannot write models error response: %v", err)
	}
}
