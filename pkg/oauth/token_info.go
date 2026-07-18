package oauth

// TokenInfo is a persisted OAuth token bundle. The JSON tags are the
// snake_case wire format shared on disk with the TypeScript client
// (`~/.kimi-code/credentials/<name>.json`), so both implementations can
// read each other's files.
type TokenInfo struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	// ExpiresAt is the Unix second when access_token expires; 0 means
	// "no known expiry" and disables refreshing.
	ExpiresAt int64  `json:"expires_at"`
	Scope     string `json:"scope"`
	TokenType string `json:"token_type"`
	// ExpiresIn is the original expires_in from the server response, in
	// seconds; it drives the refresh threshold.
	ExpiresIn int64 `json:"expires_in"`
}
