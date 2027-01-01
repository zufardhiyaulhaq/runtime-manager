// Package webhook is the built-in event sink. It sends each event as one
// signed HTTP POST.
//
// Body: the event as JSON, {id, type, time, subject: {kind, key}, data}.
// Headers: X-Event-Id, X-Event-Type, X-Event-Timestamp (Unix seconds) and
// X-Event-Signature: sha256=<hex HMAC-SHA256 of "<timestamp>.<body>">. Any 2xx answer means the event was
// taken; anything else is an error and the core sends the event again later.
package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	rmotel "github.com/zufardhiyaulhaq/runtime-manager/internal/otel"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/internal/safeurl"
)

// Header names of a webhook call.
const (
	IDHeader        = "X-Event-Id"
	TypeHeader      = "X-Event-Type"
	TimestampHeader = "X-Event-Timestamp"
	SignatureHeader = "X-Event-Signature"
)

// Timeout is the limit of one call when Options.Client is nil.
const Timeout = 10 * time.Second

// Options configures a Sink.
type Options struct {
	Name string
	// URL must be http or https. A trailing "/" is trimmed.
	URL    string
	Secret []byte
	// Client is optional. The default has a 10 second timeout and does not
	// follow redirects, so a signed body never goes to another URL.
	Client *http.Client
}

// Sink sends events to one URL.
type Sink struct {
	o   Options
	url string // scheme://host/path only, for errors
}

// New checks the options and makes a sink. Its errors never hold the secret.
func New(o Options) (*Sink, error) {
	if o.Name == "" {
		return nil, errors.New("webhook: a sink needs a name")
	}
	o.URL = strings.TrimRight(o.URL, "/")
	u, err := url.Parse(o.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("webhook %q: url must be an http or https URL with a host", o.Name)
	}
	if len(o.Secret) == 0 {
		return nil, fmt.Errorf("webhook %q: a sink needs a secret", o.Name)
	}
	if o.Client == nil {
		o.Client = &http.Client{
			Transport:     rmotel.Transport(nil),
			Timeout:       Timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	return &Sink{o: o, url: safeurl.Shown(u)}, nil
}

// Sign returns the values of TimestampHeader and SignatureHeader for a body that is
// sent at the time at.
func Sign(secret []byte, at time.Time, body []byte) (timestamp, signature string) {
	timestamp = strconv.FormatInt(at.Unix(), 10)
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(timestamp + "."))
	m.Write(body)
	return timestamp, "sha256=" + hex.EncodeToString(m.Sum(nil))
}

// Name is the configured name.
func (s *Sink) Name() string { return s.o.Name }

// Send posts the event. It returns nil only for a 2xx answer. An error names
// the method, the URL (scheme://host/path only) and the status code, never the answer body.
func (s *Sink) Send(ctx context.Context, e adapter.Event) error {
	_, err := s.Post(ctx, e)
	return err
}

// Post is Send, and gives the status code of a 2xx answer.
func (s *Sink) Post(ctx context.Context, e adapter.Event) (int, error) {
	if len(bytes.TrimSpace(e.Data)) == 0 {
		e.Data = json.RawMessage(`{}`)
	}
	body, err := json.Marshal(e)
	if err != nil {
		return 0, fmt.Errorf("webhook %q: event %s: %w", s.o.Name, e.ID, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.o.URL, bytes.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("webhook %q: POST %s: %w", s.o.Name, s.url, err)
	}
	ts, sig := Sign(s.o.Secret, time.Now(), body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(IDHeader, e.ID)
	req.Header.Set(TypeHeader, e.Type)
	req.Header.Set(TimestampHeader, ts)
	req.Header.Set(SignatureHeader, sig)
	resp, err := s.o.Client.Do(req)
	if err != nil {
		// A *url.Error repeats the URL; keep only its cause, after ours.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return 0, fmt.Errorf("webhook %q: POST %s: %w", s.o.Name, s.url, err)
	}
	defer resp.Body.Close()
	// Read a little of the body so the connection can be used again. It is
	// never put in an error.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode/100 != 2 {
		return 0, fmt.Errorf("webhook %q: POST %s answered %d", s.o.Name, s.url, resp.StatusCode)
	}
	return resp.StatusCode, nil
}
