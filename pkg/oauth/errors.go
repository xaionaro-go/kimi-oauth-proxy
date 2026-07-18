package oauth

import "fmt"

// UnauthorizedError means the OAuth server rejected the credential
// material (HTTP 401/403 or invalid_grant), or no usable token is
// stored (missing or tombstoned). It is not retryable: the user must
// re-login.
type UnauthorizedError struct {
	Reason string
}

func (e UnauthorizedError) Error() string {
	return e.Reason
}

// ConnectionError wraps a transport-level failure of an OAuth request
// (DNS, connection refused/reset, timeout). Unlike an HTTP-level
// rejection it is retryable.
type ConnectionError struct {
	Err error
}

func (e ConnectionError) Error() string {
	return fmt.Sprintf("OAuth request failed: %v", e.Err)
}

func (e ConnectionError) Unwrap() error {
	return e.Err
}
