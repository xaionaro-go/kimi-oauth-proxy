package oauth

// TokenStateKind is the three-state view of what storage holds for the
// provider, mirroring the TS client:
//   - missing: no usable file on disk ("never logged in");
//   - valid: a usable token, refresh decisions are made from ExpiresAt;
//   - revoked: a tombstone — the file exists but the previous
//     refresh_token was rejected (401/403), so a fresh process sees
//     "previously logged in, now needs re-login" instead of "never
//     logged in".
type TokenStateKind int

const (
	TokenStateMissing TokenStateKind = iota
	TokenStateValid
	TokenStateRevoked
)

// TokenState is the classified content of token storage. Token is
// populated only when Kind == TokenStateValid.
type TokenState struct {
	Kind  TokenStateKind
	Token TokenInfo
}

// classifyToken maps raw storage content to the three-state view. A nil
// token (no file / undecodable file) is "missing"; an empty AccessToken
// is the tombstone convention, i.e. "revoked".
func classifyToken(token *TokenInfo) TokenState {
	if token == nil {
		return TokenState{Kind: TokenStateMissing}
	}
	if token.AccessToken == "" {
		return TokenState{Kind: TokenStateRevoked}
	}
	return TokenState{Kind: TokenStateValid, Token: *token}
}

// revokedTombstone empties the credential material but keeps
// scope/token_type so the file still records that a login existed.
func revokedTombstone(prior TokenInfo) TokenInfo {
	return TokenInfo{
		Scope:     prior.Scope,
		TokenType: prior.TokenType,
	}
}
