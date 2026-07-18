package oauth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/facebookincubator/go-belt/tool/logger"
)

const (
	// DefaultClientID is the OAuth client ID registered for Kimi Code,
	// shared with the TS client.
	DefaultClientID = "17e5f671-d194-4dfb-9706-5516cb48c098"

	tokenEndpointPath     = "/api/oauth/token"
	maxRefreshAttempts    = 3
	refreshAttemptTimeout = 30 * time.Second
)

// RefreshClient performs the OAuth refresh_token grant against
// <oauthHost>/api/oauth/token, mirroring the TS refreshAccessToken:
// three attempts, retryable on transport errors and on
// {429,500,502,503,504}, 30s per-attempt timeout.
type RefreshClient struct {
	endpoint   string
	clientID   string
	httpClient *http.Client
	backoff    RefreshBackoff
}

type refreshClientConfig struct {
	clientID   string
	httpClient *http.Client
	backoff    RefreshBackoff
}

func defaultRefreshClientConfig() refreshClientConfig {
	return refreshClientConfig{
		clientID:   DefaultClientID,
		httpClient: &http.Client{},
		backoff:    refreshBackoffExponential{},
	}
}

// RefreshClientOption customizes NewRefreshClient.
type RefreshClientOption interface {
	apply(*refreshClientConfig)
}

// RefreshClientOptions is a list of RefreshClientOption.
type RefreshClientOptions []RefreshClientOption

func (opts RefreshClientOptions) config() refreshClientConfig {
	cfg := defaultRefreshClientConfig()
	for _, opt := range opts {
		opt.apply(&cfg)
	}
	return cfg
}

type optionRefreshClientID string

func (o optionRefreshClientID) apply(c *refreshClientConfig) { c.clientID = string(o) }

// WithRefreshClientID overrides the OAuth client ID.
func WithRefreshClientID(clientID string) RefreshClientOption {
	return optionRefreshClientID(clientID)
}

type optionRefreshHTTPClient struct{ client *http.Client }

func (o optionRefreshHTTPClient) apply(c *refreshClientConfig) { c.httpClient = o.client }

// WithRefreshHTTPClient overrides the HTTP client used for refresh
// requests.
func WithRefreshHTTPClient(client *http.Client) RefreshClientOption {
	return optionRefreshHTTPClient{client: client}
}

type optionRefreshBackoff struct{ backoff RefreshBackoff }

func (o optionRefreshBackoff) apply(c *refreshClientConfig) { c.backoff = o.backoff }

// WithRefreshClientBackoff overrides the inter-attempt backoff.
func WithRefreshClientBackoff(backoff RefreshBackoff) RefreshClientOption {
	return optionRefreshBackoff{backoff: backoff}
}

// NewRefreshClient returns a RefreshClient posting to
// <oauthHost>/api/oauth/token. The host must be an absolute URL.
//
// Note: unlike the TS client we do not send X-Msh-* device headers on
// the refresh request; a live PoC against the real server proved they
// are not required for the refresh grant.
func NewRefreshClient(
	oauthHost string,
	opts ...RefreshClientOption,
) (*RefreshClient, error) {
	parsed, err := url.Parse(oauthHost)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("invalid OAuth host %q: %w", oauthHost, err)
	}
	cfg := RefreshClientOptions(opts).config()
	return &RefreshClient{
		endpoint:   strings.TrimSuffix(oauthHost, "/") + tokenEndpointPath,
		clientID:   cfg.clientID,
		httpClient: cfg.httpClient,
		backoff:    cfg.backoff,
	}, nil
}

// Refresh exchanges refreshToken for a new token bundle. It returns an
// UnauthorizedError on HTTP 401/403 or invalid_grant, a ConnectionError
// when all attempts failed at the transport level, and a plain error
// otherwise.
func (c *RefreshClient) Refresh(
	ctx context.Context,
	refreshToken string,
) (_ TokenInfo, _err error) {
	logger.Tracef(ctx, "Refresh")
	defer func() { logger.Tracef(ctx, "/Refresh: %v", _err) }()

	form := url.Values{}
	form.Set("client_id", c.clientID)
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", refreshToken)
	body := form.Encode()

	var lastErr error
	for attempt := 0; attempt < maxRefreshAttempts; attempt++ {
		status, data, err := c.postForm(ctx, body)
		if err != nil {
			// Transport-level failure (DNS, connection refused, timeout):
			// retryable, mirroring the TS client.
			lastErr = ConnectionError{Err: err}
			if attempt < maxRefreshAttempts-1 {
				if err := sleepContext(ctx, c.backoff.RefreshBackoff(attempt)); err != nil {
					return TokenInfo{}, err
				}
				continue
			}
			return TokenInfo{}, lastErr
		}

		if status == http.StatusOK {
			if _, ok := data["access_token"].(string); ok {
				return tokenFromResponse(data, time.Now().Unix())
			}
		}

		errorCode, _ := data["error"].(string)
		detail := extractAPIErrorMessage(data)
		if status == http.StatusUnauthorized || status == http.StatusForbidden || errorCode == "invalid_grant" {
			if detail == "" {
				detail = "token refresh unauthorized"
			}
			return TokenInfo{}, UnauthorizedError{Reason: detail}
		}

		desc := detail
		if desc == "" {
			desc = fmt.Sprintf("token refresh failed (HTTP %d)", status)
		}
		switch status {
		case http.StatusTooManyRequests, http.StatusInternalServerError,
			http.StatusBadGateway, http.StatusServiceUnavailable,
			http.StatusGatewayTimeout:
			lastErr = fmt.Errorf("%s", desc)
			if attempt < maxRefreshAttempts-1 {
				logger.Debugf(ctx, "refresh attempt %d failed retryably (HTTP %d), backing off", attempt, status)
				if err := sleepContext(ctx, c.backoff.RefreshBackoff(attempt)); err != nil {
					return TokenInfo{}, err
				}
				continue
			}
			// Out of retries: surface the retryable error like the TS client.
			return TokenInfo{}, lastErr
		}
		return TokenInfo{}, fmt.Errorf("%s", desc)
	}

	// Unreachable: the loop always returns.
	return TokenInfo{}, fmt.Errorf("token refresh failed after %d attempts", maxRefreshAttempts)
}

// postForm executes one form POST with a 30s per-attempt timeout and
// parses the response body as JSON. A non-JSON body is not an error:
// the caller interprets the status with an empty data map, like the TS
// client.
func (c *RefreshClient) postForm(
	ctx context.Context,
	body string,
) (int, map[string]any, error) {
	attemptCtx, cancel := context.WithTimeout(ctx, refreshAttemptTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(attemptCtx, http.MethodPost, c.endpoint, strings.NewReader(body))
	if err != nil {
		// The endpoint was validated by NewRefreshClient; this is
		// unreachable in practice.
		return 0, nil, fmt.Errorf("cannot build refresh request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()

	data := map[string]any{}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, fmt.Errorf("cannot read refresh response body: %w", err)
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		logger.Debugf(ctx, "non-JSON refresh response (HTTP %d): %v", resp.StatusCode, err)
	}
	return resp.StatusCode, data, nil
}

// tokenFromResponse validates the load-bearing fields of a refresh
// response, mirroring the TS tokenFromResponse: reject a response
// missing access_token/refresh_token/expires_in rather than persisting
// empty strings that would fail mysteriously later.
func tokenFromResponse(
	data map[string]any,
	nowUnix int64,
) (TokenInfo, error) {
	accessToken, ok := data["access_token"].(string)
	if !ok || accessToken == "" {
		return TokenInfo{}, fmt.Errorf("OAuth response missing access_token")
	}
	refreshToken, ok := data["refresh_token"].(string)
	if !ok || refreshToken == "" {
		return TokenInfo{}, fmt.Errorf("OAuth response missing refresh_token")
	}
	expiresInRaw, ok := data["expires_in"].(float64)
	if !ok || expiresInRaw <= 0 {
		return TokenInfo{}, fmt.Errorf("OAuth response missing or invalid expires_in")
	}
	expiresIn := int64(expiresInRaw)

	scope, _ := data["scope"].(string)
	tokenType, ok := data["token_type"].(string)
	if !ok || tokenType == "" {
		tokenType = "Bearer"
	}
	return TokenInfo{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
		ExpiresAt:    nowUnix + expiresIn,
		Scope:        scope,
		TokenType:    tokenType,
		ExpiresIn:    expiresIn,
	}, nil
}

// extractAPIErrorMessage mirrors the TS extractApiErrorMessage:
// error_description/message/detail at the top level, then a string or
// nested object under "error", then the "errors" array.
func extractAPIErrorMessage(data map[string]any) string {
	for _, key := range []string{"error_description", "message", "detail"} {
		if msg := nonEmptyString(data[key]); msg != "" {
			return msg
		}
	}
	switch errValue := data["error"].(type) {
	case string:
		if msg := nonEmptyString(errValue); msg != "" {
			return msg
		}
	case map[string]any:
		for _, key := range []string{"message", "error_description", "detail", "code", "type"} {
			if msg := nonEmptyString(errValue[key]); msg != "" {
				return msg
			}
		}
	}
	if errs, ok := data["errors"].([]any); ok {
		for _, item := range errs {
			if nested, ok := item.(map[string]any); ok {
				if msg := extractAPIErrorMessage(nested); msg != "" {
					return msg
				}
			}
		}
	}
	return ""
}

func nonEmptyString(value any) string {
	str, ok := value.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(str)
}
