package responses

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xaionaro-go/kimi-oauth-proxy/pkg/oauth"
)

// staticTokenProvider is a TokenProvider test double.
type staticTokenProvider struct {
	token string
	err   error
}

func (s staticTokenProvider) EnsureFresh(
	ctx context.Context,
	force bool,
) (string, error) {
	return s.token, s.err
}

func newTestHandler(t *testing.T, upstreamURL string, provider TokenProvider) *Handler {
	t.Helper()
	handler, err := NewHandler(upstreamURL, provider)
	require.NoError(t, err)
	return handler
}

func postBody(t *testing.T, handler http.Handler, body string) *http.Response {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	return recorder.Result()
}

const minimalStreamRequest = `{"model":"k3","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}],"stream":true}`

func TestHandlerRejectsNonStreamingRequest(t *testing.T) {
	handler := newTestHandler(t, "http://127.0.0.1:1",
		staticTokenProvider{token: "fake-fresh-access-token"})

	resp := postBody(t, handler, `{"model":"k3","input":[],"stream":false}`)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	assert.Contains(t, resp.Header.Get("Content-Type"), "application/json")
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Contains(t, string(body), "stream")
}

func TestHandlerTokenFailureReturns401JSON(t *testing.T) {
	handler := newTestHandler(t, "http://127.0.0.1:1",
		staticTokenProvider{err: oauth.UnauthorizedError{
			Reason: "no OAuth token for \"kimi-code\"; run `kimi login` to authenticate",
		}})

	resp := postBody(t, handler, minimalStreamRequest)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Contains(t, string(body), "kimi login")
}

// An upstream non-2xx before any downstream byte relays status and body
// verbatim, without SSE framing.
func TestHandlerRelaysUpstreamErrorVerbatim(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTeapot)
		fmt.Fprint(w, `{"error":{"message":"teapot detail"}}`)
	}))
	defer upstream.Close()

	handler := newTestHandler(t, upstream.URL,
		staticTokenProvider{token: "fake-fresh-access-token"})

	resp := postBody(t, handler, minimalStreamRequest)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusTeapot, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, `{"error":{"message":"teapot detail"}}`, string(body))
}

func TestHandlerStreamsTranslatedEvents(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer fake-fresh-access-token", r.Header.Get("Authorization"))
		assert.Equal(t, "identity", r.Header.Get("Accept-Encoding"))
		var chatReq map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&chatReq))
		assert.Equal(t, "k3", chatReq["model"])
		assert.Equal(t, true, chatReq["stream"])

		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"id\":\"chatcmpl-FAKE\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"shim-ok\"},\"finish_reason\":null}]}\n\n")
		fmt.Fprint(w, "data: {\"id\":\"chatcmpl-FAKE\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\",\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":2,\"total_tokens\":3}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	handler := newTestHandler(t, upstream.URL,
		staticTokenProvider{token: "fake-fresh-access-token"})

	resp := postBody(t, handler, minimalStreamRequest)
	defer resp.Body.Close()

	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, resp.Header.Get("Content-Type"), "text/event-stream")
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Contains(t, string(body), `"type":"response.created"`)
	assert.Contains(t, string(body), `"type":"response.output_text.delta"`)
	assert.Contains(t, string(body), `"delta":"shim-ok"`)
	assert.Contains(t, string(body), `"type":"response.completed"`)
}

func TestHandlerRejectsMalformedBody(t *testing.T) {
	handler := newTestHandler(t, "http://127.0.0.1:1",
		staticTokenProvider{token: "fake-fresh-access-token"})

	resp := postBody(t, handler, `{not json`)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
}

func TestHandlerUpstreamTransportErrorReturns502JSON(t *testing.T) {
	handler := newTestHandler(t, "http://127.0.0.1:1",
		staticTokenProvider{token: "fake-fresh-access-token"})

	resp := postBody(t, handler, minimalStreamRequest)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusBadGateway, resp.StatusCode)
	assert.Contains(t, resp.Header.Get("Content-Type"), "application/json")
}

// After the terminal event the handler stops reading the upstream (the
// connection frees immediately; codex disconnects right after
// response.completed). Without the break the handler would hang until
// the upstream's [DONE] or close.
func TestHandlerReturnsAfterTerminalWithoutDONE(t *testing.T) {
	upstreamBlock := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !assert.True(t, ok) {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		fmt.Fprint(w, "data: {\"id\":\"chatcmpl-FAKE\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"pong\"},\"finish_reason\":null}]}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "data: {\"id\":\"chatcmpl-FAKE\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\",\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1,\"total_tokens\":2}}]}\n\n")
		flusher.Flush()
		// The upstream holds the stream open without [DONE] until the
		// test lets it go.
		<-upstreamBlock
	}))
	defer upstream.Close()
	defer close(upstreamBlock)

	handler := newTestHandler(t, upstream.URL,
		staticTokenProvider{token: "fake-fresh-access-token"})

	type result struct {
		status int
		body   string
	}
	resultCh := make(chan result, 1)
	go func() {
		resp := postBody(t, handler, minimalStreamRequest)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		assert.NoError(t, err)
		resultCh <- result{status: resp.StatusCode, body: string(body)}
	}()

	select {
	case res := <-resultCh:
		assert.Equal(t, http.StatusOK, res.status)
		assert.Contains(t, res.body, `"type":"response.completed"`)
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not return after the terminal event without [DONE]")
	}
}

// The non-2xx relay preserves the rate-limit headers codex honors
// (Content-Type, Retry-After, X-Request-Id), same policy as pkg/models.
func TestHandlerRelays429WithRateLimitHeaders(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "23")
		w.Header().Set("X-Request-Id", "req_FAKE456")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"message":"slow down"}}`)
	}))
	defer upstream.Close()

	handler := newTestHandler(t, upstream.URL,
		staticTokenProvider{token: "fake-fresh-access-token"})

	resp := postBody(t, handler, minimalStreamRequest)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusTooManyRequests, resp.StatusCode)
	assert.Equal(t, "23", resp.Header.Get("Retry-After"))
	assert.Equal(t, "req_FAKE456", resp.Header.Get("X-Request-Id"))
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, `{"error":{"message":"slow down"}}`, string(body))
}
