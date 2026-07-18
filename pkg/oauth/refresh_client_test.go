package oauth

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// zeroRefreshBackoff removes the inter-attempt sleeps in tests.
type zeroRefreshBackoff struct{}

func (zeroRefreshBackoff) RefreshBackoff(attempt int) time.Duration { return 0 }

func newTestRefreshClient(t *testing.T, serverURL string) *RefreshClient {
	t.Helper()
	client, err := NewRefreshClient(serverURL,
		WithRefreshClientBackoff(zeroRefreshBackoff{}),
	)
	require.NoError(t, err)
	return client
}

func validTokenResponse(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{"access_token":"fake-access-token","refresh_token":"fake-refresh-token","expires_in":900,"scope":"kimi-code","token_type":"Bearer"}`)
}

func TestRefreshClientRetries503Then200(t *testing.T) {
	var requests atomic.Int32
	var gotForm url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		gotForm, _ = url.ParseQuery(string(body))
		assert.Equal(t, "/api/oauth/token", r.URL.Path)
		assert.Equal(t, "application/x-www-form-urlencoded", r.Header.Get("Content-Type"))
		if requests.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		validTokenResponse(w)
	}))
	defer srv.Close()

	before := time.Now().Unix()
	token, err := newTestRefreshClient(t, srv.URL).Refresh(context.Background(), "fake-old-refresh-token")
	require.NoError(t, err)
	after := time.Now().Unix()

	assert.Equal(t, int32(2), requests.Load())
	assert.Equal(t, "fake-access-token", token.AccessToken)
	assert.Equal(t, "fake-refresh-token", token.RefreshToken)
	assert.Equal(t, int64(900), token.ExpiresIn)
	assert.Equal(t, "kimi-code", token.Scope)
	assert.Equal(t, "Bearer", token.TokenType)
	assert.GreaterOrEqual(t, token.ExpiresAt, before+900)
	assert.LessOrEqual(t, token.ExpiresAt, after+900)

	assert.Equal(t, DefaultClientID, gotForm.Get("client_id"))
	assert.Equal(t, "refresh_token", gotForm.Get("grant_type"))
	assert.Equal(t, "fake-old-refresh-token", gotForm.Get("refresh_token"))
}

func TestRefreshClientUnauthorized(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":"invalid_grant","error_description":"refresh token expired"}`)
	}))
	defer srv.Close()

	_, err := newTestRefreshClient(t, srv.URL).Refresh(context.Background(), "fake-old-refresh-token")
	require.Error(t, err)
	assert.ErrorAs(t, err, &UnauthorizedError{})
	assert.Contains(t, err.Error(), "refresh token expired")
	// 401 is not retryable: exactly one attempt.
	assert.Equal(t, int32(1), requests.Load())
}

func TestRefreshClientInvalidGrantWithoutUnauthorizedStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"error":"invalid_grant"}`)
	}))
	defer srv.Close()

	_, err := newTestRefreshClient(t, srv.URL).Refresh(context.Background(), "fake-old-refresh-token")
	require.Error(t, err)
	assert.ErrorAs(t, err, &UnauthorizedError{})
}

func TestRefreshClientExhaustsRetries(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	_, err := newTestRefreshClient(t, srv.URL).Refresh(context.Background(), "fake-old-refresh-token")
	require.Error(t, err)
	assert.NotErrorAs(t, err, &UnauthorizedError{})
	assert.Equal(t, int32(3), requests.Load())
}

func TestRefreshClientNonRetryableStatus(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error_description":"bad request detail"}`)
	}))
	defer srv.Close()

	_, err := newTestRefreshClient(t, srv.URL).Refresh(context.Background(), "fake-old-refresh-token")
	require.Error(t, err)
	assert.NotErrorAs(t, err, &UnauthorizedError{})
	assert.Contains(t, err.Error(), "bad request detail")
	assert.Equal(t, int32(1), requests.Load())
}

func TestRefreshClientRetriesTransportError(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			// Kill the connection without responding: a transport-level
			// failure, which must be retried like in the TS client.
			hijacker, ok := w.(http.Hijacker)
			if !assert.True(t, ok) {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			conn, _, err := hijacker.Hijack()
			if !assert.NoError(t, err) {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			assert.NoError(t, conn.Close())
			return
		}
		validTokenResponse(w)
	}))
	defer srv.Close()

	token, err := newTestRefreshClient(t, srv.URL).Refresh(context.Background(), "fake-old-refresh-token")
	require.NoError(t, err)
	assert.Equal(t, "fake-access-token", token.AccessToken)
	assert.Equal(t, int32(2), requests.Load())
}

func TestRefreshClientValidatesResponse(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "missing access_token", body: `{"refresh_token":"fake-refresh-token","expires_in":900}`},
		{name: "missing refresh_token", body: `{"access_token":"fake-access-token","expires_in":900}`},
		{name: "missing expires_in", body: `{"access_token":"fake-access-token","refresh_token":"fake-refresh-token"}`},
		{name: "zero expires_in", body: `{"access_token":"fake-access-token","refresh_token":"fake-refresh-token","expires_in":0}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()

			_, err := newTestRefreshClient(t, srv.URL).Refresh(context.Background(), "fake-old-refresh-token")
			require.Error(t, err)
			assert.NotErrorAs(t, err, &UnauthorizedError{})
		})
	}
}
