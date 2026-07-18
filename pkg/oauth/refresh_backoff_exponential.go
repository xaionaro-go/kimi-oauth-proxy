package oauth

import "time"

// refreshBackoffExponential is the TS-faithful backoff: 2^attempt
// seconds, i.e. sleeps of 1s and 2s between the three attempts.
type refreshBackoffExponential struct{}

func (refreshBackoffExponential) RefreshBackoff(attempt int) time.Duration {
	return time.Duration(1<<attempt) * time.Second
}
