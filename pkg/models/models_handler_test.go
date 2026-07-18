package models

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/facebookincubator/go-belt/tool/logger"
	"github.com/facebookincubator/go-belt/tool/logger/adapter"
	"github.com/facebookincubator/go-belt/tool/logger/types"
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

// relayRecorder records whether the verbatim relay was invoked and
// answers with canned relay output.
type relayRecorder struct {
	called bool
}

func (r *relayRecorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.called = true
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, `{"relay":"verbatim"}`)
}

func newTestHandler(t *testing.T, upstreamURL string, relay http.Handler) *Handler {
	t.Helper()
	handler, err := NewHandler(upstreamURL,
		staticTokenProvider{token: "fake-fresh-access-token"}, relay)
	require.NoError(t, err)
	return handler
}

func getModels(t *testing.T, handler http.Handler, rawQuery string) *http.Response {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/v1/models"+rawQuery, nil)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	return recorder.Result()
}

// Without client_version the handler relays verbatim (codex is the only
// known client that sends it).
func TestHandlerWithoutClientVersionRelays(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("upstream must not be called on the relay path")
	}))
	defer upstream.Close()
	relay := &relayRecorder{}

	resp := getModels(t, newTestHandler(t, upstream.URL, relay), "")
	defer resp.Body.Close()

	assert.True(t, relay.called)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, `{"relay":"verbatim"}`, string(body))
}

// With client_version the handler fetches upstream and translates.
func TestHandlerWithClientVersionTranslates(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer fake-fresh-access-token", r.Header.Get("Authorization"))
		assert.Equal(t, "identity", r.Header.Get("Accept-Encoding"))
		assert.Equal(t, "client_version="+pinnedCodexVersion, r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, upstreamFixture)
	}))
	defer upstream.Close()
	relay := &relayRecorder{}

	resp := getModels(t, newTestHandler(t, upstream.URL, relay), "?client_version="+pinnedCodexVersion)
	defer resp.Body.Close()

	assert.False(t, relay.called)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Contains(t, string(body), `"models"`)
	assert.Contains(t, string(body), `"slug":"k3"`)
	assert.Contains(t, string(body), `"context_window":1048576`)
	assert.NotContains(t, string(body), `"data"`)
}

// An invalid upstream catalog relays verbatim (never a partial
// translation).
func TestHandlerInvalidUpstreamRelaysVerbatim(t *testing.T) {
	const invalidBody = `{"data":[{"id":"","context_length":262144}]}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, invalidBody)
	}))
	defer upstream.Close()

	resp := getModels(t, newTestHandler(t, upstream.URL, &relayRecorder{}), "?client_version="+pinnedCodexVersion)
	defer resp.Body.Close()

	require.Equal(t, http.StatusOK, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, invalidBody, string(body))
}

// An undecodable upstream body relays verbatim too.
func TestHandlerUndecodableUpstreamRelaysVerbatim(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{not json`)
	}))
	defer upstream.Close()

	resp := getModels(t, newTestHandler(t, upstream.URL, &relayRecorder{}), "?client_version="+pinnedCodexVersion)
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, `{not json`, string(body))
}

// An upstream non-2xx relays status, Content-Type and body verbatim.
func TestHandlerNon2xxRelaysVerbatim(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTeapot)
		fmt.Fprint(w, `{"error":{"message":"teapot"}}`)
	}))
	defer upstream.Close()

	resp := getModels(t, newTestHandler(t, upstream.URL, &relayRecorder{}), "?client_version="+pinnedCodexVersion)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusTeapot, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, `{"error":{"message":"teapot"}}`, string(body))
}

// A transport failure on the handler's own GET answers 502 JSON.
func TestHandlerTransportErrorReturns502(t *testing.T) {
	resp := getModels(t, newTestHandler(t, "http://127.0.0.1:1", &relayRecorder{}), "?client_version="+pinnedCodexVersion)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusBadGateway, resp.StatusCode)
	assert.Contains(t, resp.Header.Get("Content-Type"), "application/json")
}

// A token failure answers 401 for an unauthorized token, 502 otherwise.
func TestHandlerTokenFailure(t *testing.T) {
	handler, err := NewHandler("http://127.0.0.1:1",
		staticTokenProvider{err: oauth.UnauthorizedError{
			Reason: "no OAuth token for \"kimi-code\"; run `kimi login` to authenticate",
		}}, &relayRecorder{})
	require.NoError(t, err)

	resp := getModels(t, handler, "?client_version="+pinnedCodexVersion)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Contains(t, string(body), "kimi login")
}

// The verbatim relay copies Retry-After and X-Request-Id when the
// upstream sends them (codex reads rate-limit headers).
func TestHandlerRelayVerbatimCopiesRateLimitHeaders(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "17")
		w.Header().Set("X-Request-Id", "req_FAKE123")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"message":"slow down"}}`)
	}))
	defer upstream.Close()

	resp := getModels(t, newTestHandler(t, upstream.URL, &relayRecorder{}), "?client_version="+pinnedCodexVersion)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusTooManyRequests, resp.StatusCode)
	assert.Equal(t, "17", resp.Header.Get("Retry-After"))
	assert.Equal(t, "req_FAKE123", resp.Header.Get("X-Request-Id"))
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, `{"error":{"message":"slow down"}}`, string(body))
}

// A differing client_version warns exactly once per process (handler
// lifetime), no matter how many requests carry it.
func TestHandlerStaleVersionWarnsOnce(t *testing.T) {
	lines, ctx := recordingLogger()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, upstreamFixture)
	}))
	defer upstream.Close()
	handler := newTestHandler(t, upstream.URL, &relayRecorder{})

	for i := 0; i < 3; i++ {
		req := httptest.NewRequest(http.MethodGet, "/v1/models?client_version=9.9.9-test", nil).WithContext(ctx)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		recorder.Result().Body.Close()
	}

	assert.Equal(t, 1, countLinesContaining(lines(), "differs from the pinned codex version"))
}

// The pinned client_version never warns.
func TestHandlerPinnedVersionNeverWarns(t *testing.T) {
	lines, ctx := recordingLogger()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, upstreamFixture)
	}))
	defer upstream.Close()
	handler := newTestHandler(t, upstream.URL, &relayRecorder{})

	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodGet, "/v1/models?client_version="+pinnedCodexVersion, nil).WithContext(ctx)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		recorder.Result().Body.Close()
	}

	assert.Equal(t, 0, countLinesContaining(lines(), "differs from the pinned codex version"))
}

// recordingLogger returns a line-slice accessor and a ctx carrying a
// logger that records every emitted line (Debug and up; the adapter
// default is LevelUndefined, which swallows everything).
func recordingLogger() (func() []string, context.Context) {
	var mu sync.Mutex
	var lines []string
	testLogger := adapter.LoggerFromPrintf(func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, fmt.Sprintf(format, args...))
	}).WithLevel(types.LevelDebug)
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string{}, lines...)
	}, logger.CtxWithLogger(context.Background(), testLogger)
}

func countLinesContaining(lines []string, substr string) int {
	count := 0
	for _, line := range lines {
		if strings.Contains(line, substr) {
			count++
		}
	}
	return count
}
