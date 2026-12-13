package server

import (
	"net/http"
	"time"
)

// WithOIDCRetry sets the wait between failed discovery attempts, so a test
// does not wait the default 30 s.
func WithOIDCRetry(d time.Duration) Option {
	return func(o *options) { o.oidcRetry = d }
}

// WithTimeouts sets the connection limits, so a test does not wait for the
// default ones.
func WithTimeouts(header, read, idle time.Duration) Option {
	return func(o *options) { o.timeouts = &timeouts{header: header, read: read, idle: idle} }
}

// DefaultHTTPServer is the server of both listeners, with the limits Run uses.
func DefaultHTTPServer() *http.Server { return newHTTPServer(http.NotFoundHandler(), defaultTimeouts) }

// ShutdownDrain is how long running calls have at the stop.
const ShutdownDrain = shutdownDrain
