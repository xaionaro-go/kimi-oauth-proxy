package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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

func newTestProxy(t *testing.T, upstreamBase string, provider TokenProvider) *httptest.Server {
	t.Helper()
	proxy, err := NewReverseProxy(upstreamBase, provider)
	require.NoError(t, err)
	srv := httptest.NewServer(proxy)
	t.Cleanup(srv.Close)
	return srv
}

func TestReverseProxyRewritesRequest(t *testing.T) {
	type observed struct {
		authorization  string
		xApiKey        string
		acceptEncoding []string
		host           string
		path           string
		rawQuery       string
		xForwardedFor  string
		custom         string
	}
	observedCh := make(chan observed, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		observedCh <- observed{
			authorization:  r.Header.Get("Authorization"),
			xApiKey:        r.Header.Get("X-Api-Key"),
			acceptEncoding: r.Header.Values("Accept-Encoding"),
			host:           r.Host,
			path:           r.URL.Path,
			rawQuery:       r.URL.RawQuery,
			xForwardedFor:  r.Header.Get("X-Forwarded-For"),
			custom:         r.Header.Get("X-Custom-Header"),
		}
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer upstream.Close()

	proxySrv := newTestProxy(t, upstream.URL+"/coding",
		staticTokenProvider{token: "fake-fresh-access-token"})

	req, err := http.NewRequest(http.MethodPost,
		proxySrv.URL+"/v1/chat/completions?stream=true",
		strings.NewReader(`{"model":"k3"}`))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer dummy-incoming-token")
	req.Header.Set("X-Api-Key", "dummy-incoming-api-key")
	req.Header.Set("Accept-Encoding", "gzip, br")
	req.Header.Set("X-Custom-Header", "custom-value")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	_, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	got := <-observedCh
	// The incoming Authorization is replaced with the fresh bearer.
	assert.Equal(t, "Bearer fake-fresh-access-token", got.authorization)
	// A client console API key must never reach upstream: the upstream
	// validates x-api-key with priority over Authorization and 401s;
	// OAuth rides only in Authorization.
	assert.Equal(t, "", got.xApiKey)
	// Identity encoding is pinned (a bare delete would let the transport
	// re-add gzip).
	assert.Equal(t, []string{"identity"}, got.acceptEncoding)
	// SetURL clears Out.Host, so the upstream sees its own host, not the
	// proxy's inbound Host.
	assert.Equal(t, upstream.Listener.Addr().String(), got.host)
	// The upstream base path is joined with the inbound path; the query
	// survives.
	assert.Equal(t, "/coding/v1/chat/completions", got.path)
	assert.Equal(t, "stream=true", got.rawQuery)
	// No SetXForwarded.
	assert.Equal(t, "", got.xForwardedFor)
	// Unrelated headers pass through.
	assert.Equal(t, "custom-value", got.custom)
}

func TestReverseProxyStreamsSSEIncrementally(t *testing.T) {
	sentFirst := make(chan struct{})
	allowRest := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !assert.True(t, ok) {
			// No flush support: the test cannot work; answer 500 so the
			// outer assertions fail instead of hanging.
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		fmt.Fprint(w, "data: chunk-1\n\n")
		flusher.Flush()
		close(sentFirst)
		<-allowRest
		fmt.Fprint(w, "data: chunk-2\n\n")
		flusher.Flush()
	}))
	defer upstream.Close()

	proxySrv := newTestProxy(t, upstream.URL,
		staticTokenProvider{token: "fake-fresh-access-token"})

	resp, err := http.Get(proxySrv.URL + "/v1/chat/completions")
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	// The upstream has flushed chunk-1 and now blocks. The first chunk
	// must still arrive at the client: if the proxy buffered the whole
	// body this read would deadlock.
	<-sentFirst
	firstChunk := make([]byte, len("data: chunk-1\n\n"))
	readDone := make(chan error, 1)
	go func() {
		_, err := io.ReadFull(resp.Body, firstChunk)
		readDone <- err
	}()
	select {
	case err := <-readDone:
		require.NoError(t, err)
		assert.Equal(t, "data: chunk-1\n\n", string(firstChunk))
	case <-time.After(5 * time.Second):
		t.Fatal("first SSE chunk did not arrive while the upstream was still streaming")
	}

	close(allowRest)
	rest, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, "data: chunk-2\n\n", string(rest))
}

func TestReverseProxyMissingTokenReturns401JSON(t *testing.T) {
	upstreamCalled := false
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalled = true
	}))
	defer upstream.Close()

	proxySrv := newTestProxy(t, upstream.URL,
		staticTokenProvider{err: oauth.UnauthorizedError{
			Reason: "no OAuth token for \"kimi-code\"; run `kimi login` to authenticate",
		}})

	resp, err := http.Get(proxySrv.URL + "/v1/chat/completions")
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	assert.Contains(t, resp.Header.Get("Content-Type"), "application/json")
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	var parsed map[string]string
	require.NoError(t, json.Unmarshal(body, &parsed))
	assert.Contains(t, parsed["error"], "kimi login")
	assert.False(t, upstreamCalled)
}

func TestReverseProxyTokenResolutionFailureReturns502JSON(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer upstream.Close()

	proxySrv := newTestProxy(t, upstream.URL,
		staticTokenProvider{err: errors.New("OAuth server unreachable")})

	resp, err := http.Get(proxySrv.URL + "/v1/chat/completions")
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusBadGateway, resp.StatusCode)
	assert.Contains(t, resp.Header.Get("Content-Type"), "application/json")
}

func TestReverseProxyUpstreamFailureReturns502JSON(t *testing.T) {
	// Port 1 is reserved and refuses connections: the transport fails
	// and the ReverseProxy's ErrorHandler must answer 502 JSON.
	proxySrv := newTestProxy(t, "http://127.0.0.1:1",
		staticTokenProvider{token: "fake-fresh-access-token"})

	resp, err := http.Get(proxySrv.URL + "/v1/chat/completions")
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusBadGateway, resp.StatusCode)
	assert.Contains(t, resp.Header.Get("Content-Type"), "application/json")
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Contains(t, string(body), "error")
}

// The proxy wired to a real OAuth Manager (temp KIMI_CODE_HOME via
// constructor injection) injects the bearer read from disk.
func TestReverseProxyWithRealManager(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()

	storage := oauth.NewFileTokenStorage(filepath.Join(home, "credentials"))
	require.NoError(t, storage.Save(ctx, oauth.ProviderName, oauth.TokenInfo{
		AccessToken:  "fake-fresh-access-token",
		RefreshToken: "fake-refresh-token",
		ExpiresAt:    time.Now().Unix() + 3600,
		Scope:        "kimi-code",
		TokenType:    "Bearer",
		ExpiresIn:    900,
	}))
	// The refresher points at a dead address: with a fresh token on disk
	// it must never be called.
	refresher, err := oauth.NewRefreshClient("http://127.0.0.1:1")
	require.NoError(t, err)
	lock := oauth.NewRefreshLock(filepath.Join(home, "oauth", oauth.ProviderName))
	manager := oauth.NewManager(storage, refresher, lock)

	authorizationCh := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorizationCh <- r.Header.Get("Authorization")
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer upstream.Close()

	proxySrv := newTestProxy(t, upstream.URL, manager)
	resp, err := http.Get(proxySrv.URL + "/v1/models")
	require.NoError(t, err)
	defer resp.Body.Close()
	_, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "Bearer fake-fresh-access-token", <-authorizationCh)
}
