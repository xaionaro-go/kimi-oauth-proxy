// Package responses implements the Responses API -> chat completions
// translation shim for codex-cli, which speaks only wire_api=responses
// while the upstream has no /responses endpoint.
package responses

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"syscall"

	"github.com/facebookincubator/go-belt/tool/logger"

	"github.com/xaionaro-go/kimi-oauth-proxy/pkg/oauth"
)

// TokenProvider resolves a fresh access token per request. Declared
// locally so this package does not depend on pkg/proxy.
type TokenProvider interface {
	EnsureFresh(ctx context.Context, force bool) (string, error)
}

// Handler serves POST /v1/responses: it translates the request to a
// streaming chat completions call against the upstream and translates
// the chunks back to Responses SSE.
type Handler struct {
	upstreamURL   string
	tokenProvider TokenProvider
	httpClient    *http.Client
}

// NewHandler validates the upstream chat-completions URL and returns
// the handler.
func NewHandler(
	upstreamChatCompletionsURL string,
	tokenProvider TokenProvider,
) (*Handler, error) {
	parsed, err := url.Parse(upstreamChatCompletionsURL)
	if err != nil {
		return nil, fmt.Errorf("cannot parse upstream chat completions URL %q: %w", upstreamChatCompletionsURL, err)
	}
	if parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("upstream chat completions URL %q has no scheme or host", upstreamChatCompletionsURL)
	}
	return &Handler{
		upstreamURL:   upstreamChatCompletionsURL,
		tokenProvider: tokenProvider,
		httpClient:    &http.Client{},
	}, nil
}

func (h *Handler) ServeHTTP(
	w http.ResponseWriter,
	r *http.Request,
) {
	ctx := r.Context()

	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSONError(ctx, r, w, http.StatusBadRequest, fmt.Sprintf("cannot read request body: %v", err))
		return
	}
	var req ResponsesRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSONError(ctx, r, w, http.StatusBadRequest, fmt.Sprintf("cannot parse Responses request: %v", err))
		return
	}
	if !req.Stream {
		// codex always requests stream:true; the shim is a streaming
		// translator and has no non-streaming path.
		writeJSONError(ctx, r, w, http.StatusBadRequest, "only stream=true requests are supported")
		return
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

	translated, err := TranslateRequest(ctx, req)
	if err != nil {
		writeJSONError(ctx, r, w, http.StatusBadRequest, fmt.Sprintf("cannot translate request: %v", err))
		return
	}
	upstreamBody, err := json.Marshal(translated.Request)
	if err != nil {
		writeJSONError(ctx, r, w, http.StatusInternalServerError, fmt.Sprintf("cannot encode chat request: %v", err))
		return
	}

	// The upstream request rides on the inbound request's ctx: a client
	// disconnect cancels it.
	upstreamReq, err := http.NewRequestWithContext(ctx, http.MethodPost, h.upstreamURL, bytes.NewReader(upstreamBody))
	if err != nil {
		writeJSONError(ctx, r, w, http.StatusInternalServerError, fmt.Sprintf("cannot build upstream request: %v", err))
		return
	}
	upstreamReq.Header.Set("Authorization", "Bearer "+token)
	upstreamReq.Header.Set("Content-Type", "application/json")
	upstreamReq.Header.Set("Accept", "text/event-stream")
	// Pin identity encoding: a transparent gzip would break the SSE
	// scanner.
	upstreamReq.Header.Set("Accept-Encoding", "identity")

	upstreamResp, err := h.httpClient.Do(upstreamReq)
	if err != nil {
		logger.Errorf(ctx, "upstream request failed: %v", err)
		writeJSONError(ctx, r, w, http.StatusBadGateway, fmt.Sprintf("upstream request failed: %v", err))
		return
	}
	defer upstreamResp.Body.Close()

	// A non-2xx BEFORE any downstream byte relays status and body
	// verbatim (no SSE framing), preserving the rate-limit headers codex
	// honors (see the three-site header-policy comment above).
	if upstreamResp.StatusCode < 200 || upstreamResp.StatusCode >= 300 {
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
		if _, err := io.Copy(w, upstreamResp.Body); err != nil {
			logger.Errorf(ctx, "cannot relay upstream error body: %v", err)
		}
		logger.Debugf(ctx, "%s %s -> %d (relayed verbatim)", r.Method, r.URL.Path, upstreamResp.StatusCode)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	if flusher != nil {
		flusher.Flush()
	}

	// Per-request log: method, path, the stream's initial status and
	// which terminal event was sent ("-" when the stream aborted before
	// any terminal) — never headers, tokens or argument bodies. The
	// status field keeps `-> [0-9]+` queries matching every request.
	terminalType := h.streamResponses(ctx, w, flusher, upstreamResp.Body, translated.ToolNames)
	if terminalType == "" {
		terminalType = "-"
	}
	logger.Debugf(ctx, "%s %s -> %d %s", r.Method, r.URL.Path, http.StatusOK, terminalType)
}

// streamResponses drives the chunk->SSE translation loop, flushing per
// event, and reports which terminal event was sent ("" when the stream
// aborted pre-terminal).
func (h *Handler) streamResponses(
	ctx context.Context,
	w io.Writer,
	flusher http.Flusher,
	upstreamBody io.Reader,
	toolNames *ToolNameUnflattener,
) string {
	sink := &sseEventSink{w: w, flusher: flusher}
	translator := NewStreamTranslator(sink, toolNames)
	if err := translator.Start(ctx); err != nil {
		logDownstreamWriteFailure(ctx, "response.created", err)
		return translator.TerminalType()
	}

	scanner := NewChatSSEScanner(upstreamBody)
loop:
	for scanner.Next() {
		data := scanner.Data()
		if data == DoneSentinel {
			break loop
		}
		var chunk ChatCompletionChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			// Mirror the codex parser, which skips unparseable events.
			logger.Warnf(ctx, "skipping unparseable upstream frame: %v", err)
			continue
		}
		if err := translator.OnChunk(ctx, chunk); err != nil {
			logDownstreamWriteFailure(ctx, "mid-stream", err)
			return translator.TerminalType()
		}
		// The terminal event is out: stop reading (codex disconnects
		// right after response.completed) so the upstream connection
		// frees instead of idling to [DONE].
		if translator.TerminalType() != "" {
			break loop
		}
	}
	if err := scanner.Err(); err != nil {
		logger.Warnf(ctx, "upstream stream scanner error: %v", err)
		if err := translator.OnStreamError(ctx, err); err != nil {
			logDownstreamWriteFailure(ctx, "response.failed", err)
		}
		return translator.TerminalType()
	}
	if err := translator.OnStreamEnd(ctx); err != nil {
		logDownstreamWriteFailure(ctx, "stream end", err)
	}
	return translator.TerminalType()
}

// logDownstreamWriteFailure warns on abnormal downstream write
// failures; routine aborts (client canceled the request, disconnected
// mid-stream) stay Debug.
func logDownstreamWriteFailure(
	ctx context.Context,
	where string,
	err error,
) {
	if isExpectedDisconnect(err) {
		logger.Debugf(ctx, "downstream write aborted at %s: %v", where, err)
		return
	}
	logger.Warnf(ctx, "downstream write failed at %s: %v", where, err)
}

// isExpectedDisconnect matches the clearly-expected aborts of a client
// going away: request cancellation and a closed/reset connection.
func isExpectedDisconnect(err error) bool {
	return errors.Is(err, context.Canceled) ||
		errors.Is(err, io.ErrClosedPipe) ||
		errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ECONNRESET)
}

// sseEventSink writes each event as one `data:` SSE frame and flushes.
type sseEventSink struct {
	w       io.Writer
	flusher http.Flusher
}

func (s *sseEventSink) Emit(event ResponsesStreamEvent) error {
	payload, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("cannot encode event %q: %w", event.Type, err)
	}
	if _, err := fmt.Fprintf(s.w, "data: %s\n\n", payload); err != nil {
		return err
	}
	if s.flusher != nil {
		s.flusher.Flush()
	}
	return nil
}

func writeJSONError(
	ctx context.Context,
	r *http.Request,
	w http.ResponseWriter,
	status int,
	message string,
) {
	// Per-request log for every JSON-error exit, exactly one line; the
	// SSE and relay paths log their own single line instead.
	logger.Debugf(ctx, "%s %s -> %d", r.Method, r.URL.Path, status)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(map[string]string{"error": message}); err != nil {
		logger.Errorf(ctx, "cannot write shim error response: %v", err)
	}
}
