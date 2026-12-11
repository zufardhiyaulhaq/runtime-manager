// Package hmacsig signs a body the way runtime-manager signs approval
// callbacks and webhook events: "sha256=<hex HMAC-SHA256 of "<timestamp>.<body>">",
// where timestamp is Unix seconds.
package hmacsig

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"time"
)

// Sign returns the timestamp and the signature for body at time t.
func Sign(secret []byte, t time.Time, body []byte) (timestamp, signature string) {
	timestamp = strconv.FormatInt(t.Unix(), 10)
	return timestamp, "sha256=" + hex.EncodeToString(MAC(secret, timestamp, body))
}

// MAC is the raw HMAC-SHA256 of "<timestamp>.<body>".
func MAC(secret []byte, timestamp string, body []byte) []byte {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(timestamp))
	m.Write([]byte("."))
	m.Write(body)
	return m.Sum(nil)
}
