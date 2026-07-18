package oauth

import "time"

// RefreshBackoff decides how long to wait before the next refresh
// attempt for a given zero-based attempt index.
type RefreshBackoff interface {
	RefreshBackoff(attempt int) time.Duration
}
