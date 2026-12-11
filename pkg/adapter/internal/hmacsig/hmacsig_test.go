package hmacsig

import (
	"testing"
	"time"
)

// TestSignKnownValue pins the scheme: HMAC-SHA256 of "<ts>.<body>", hex, with
// a "sha256=" prefix. Receivers depend on it.
func TestSignKnownValue(t *testing.T) {
	ts, sig := Sign([]byte("key"), time.Unix(1700000000, 0), []byte(`{"a":1}`))
	if ts != "1700000000" {
		t.Errorf("timestamp = %q", ts)
	}
	// printf '1700000000.{"a":1}' | openssl dgst -sha256 -hmac key
	if want := "sha256=a438e398bfafc57e4396bb7fc2304422f0f768e965d073ca313cb52e22e6ad03"; sig != want {
		t.Errorf("signature = %q, want %q", sig, want)
	}
}
