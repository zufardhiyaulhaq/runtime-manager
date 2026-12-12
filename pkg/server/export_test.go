package server

import "time"

// WithOIDCRetry sets the wait between failed discovery attempts, so a test
// does not wait the default 30 s.
func WithOIDCRetry(d time.Duration) Option {
	return func(o *options) { o.oidcRetry = d }
}
