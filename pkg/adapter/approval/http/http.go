// Package http is the built-in approval gate that talks to an outside approval
// service over HTTP.
//
// Request: POST <url> with a JSON body, answer {"ref": "..."}.
// Status: GET <url>/<ref>, answer {"state": "pending|approved|rejected", "message": "..."}.
// Callback: the approval service may POST {ref, state, message} to the
// callback_url. The headers are X-Approval-Timestamp (Unix seconds) and
// X-Approval-Signature: sha256=<hex HMAC-SHA256 of "<timestamp>.<body>">.
package http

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
	nethttp "net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// Header names of a signed callback.
const (
	TimestampHeader = "X-Approval-Timestamp"
	SignatureHeader = "X-Approval-Signature"
)

// Window is how far a callback timestamp may be from now.
const Window = 5 * time.Minute

const maxBody = 1 << 20

// Options configures a Gate.
type Options struct {
	Name   string
	URL    string
	Secret []byte
	// Token, when set, is sent as "Authorization: Bearer <Token>".
	Token  string
	Client *nethttp.Client
}

// Gate is an approval gate over HTTP.
type Gate struct{ o Options }

// New makes a gate. Without a Client it uses one with a 30 second timeout.
func New(o Options) *Gate {
	if o.Client == nil {
		o.Client = &nethttp.Client{Timeout: 30 * time.Second}
	}
	o.URL = strings.TrimRight(o.URL, "/")
	return &Gate{o: o}
}

// Name is the configured name.
func (g *Gate) Name() string { return g.o.Name }

type requestBody struct {
	OperationID string `json:"operation_id"`
	Kind        string `json:"kind"`
	Cluster     string `json:"cluster"`
	Instance    string `json:"instance"`
	Actor       string `json:"actor"`
	ApprovalRef string `json:"approval_ref"`
	Summary     string `json:"summary"`
	CallbackURL string `json:"callback_url"`
}

// Request opens a ticket and returns its ref.
func (g *Gate) Request(ctx context.Context, r adapter.ApprovalRequest) (string, error) {
	b, err := json.Marshal(requestBody{r.OperationID, r.Kind, r.Cluster, r.Instance, r.Actor, r.ApprovalRef, r.Summary, r.CallbackURL})
	if err != nil {
		return "", err
	}
	req, err := nethttp.NewRequestWithContext(ctx, nethttp.MethodPost, g.o.URL, bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	var out struct {
		Ref string `json:"ref"`
	}
	if err := g.do(req, &out); err != nil {
		return "", err
	}
	if out.Ref == "" {
		return "", fmt.Errorf("approval gate %q: the answer has no ref", g.o.Name)
	}
	return out.Ref, nil
}

// Status asks for the decision on a ref.
func (g *Gate) Status(ctx context.Context, ref string) (adapter.ApprovalDecision, error) {
	req, err := nethttp.NewRequestWithContext(ctx, nethttp.MethodGet, g.o.URL+"/"+url.PathEscape(ref), nil)
	if err != nil {
		return adapter.ApprovalDecision{}, err
	}
	var out struct {
		State   string `json:"state"`
		Message string `json:"message"`
	}
	if err := g.do(req, &out); err != nil {
		return adapter.ApprovalDecision{}, err
	}
	st, err := parseState(out.State)
	if err != nil {
		return adapter.ApprovalDecision{}, fmt.Errorf("approval gate %q: %w", g.o.Name, err)
	}
	return adapter.ApprovalDecision{State: st, Message: out.Message}, nil
}

func (g *Gate) do(req *nethttp.Request, out any) error {
	req.Header.Set("Accept", "application/json")
	if g.o.Token != "" {
		req.Header.Set("Authorization", "Bearer "+g.o.Token)
	}
	resp, err := g.o.Client.Do(req)
	if err != nil {
		return fmt.Errorf("approval gate %q: %w", g.o.Name, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return fmt.Errorf("approval gate %q: %w", g.o.Name, err)
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("approval gate %q: %s %s answered %d", g.o.Name, req.Method, req.URL.Redacted(), resp.StatusCode)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("approval gate %q: the answer is not valid JSON: %w", g.o.Name, err)
	}
	return nil
}

func parseState(s string) (adapter.ApprovalState, error) {
	switch st := adapter.ApprovalState(s); st {
	case adapter.ApprovalPending, adapter.ApprovalApproved, adapter.ApprovalRejected:
		return st, nil
	}
	return "", fmt.Errorf("unknown state %q", s)
}

// Sign returns the timestamp and signature headers for a callback body. An
// approval service (or a test) uses it to build a valid callback.
func Sign(secret []byte, t time.Time, body []byte) (timestamp, signature string) {
	timestamp = strconv.FormatInt(t.Unix(), 10)
	return timestamp, "sha256=" + hex.EncodeToString(mac(secret, timestamp, body))
}

func mac(secret []byte, timestamp string, body []byte) []byte {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(timestamp))
	m.Write([]byte("."))
	m.Write(body)
	return m.Sum(nil)
}

// VerifyCallback checks the signature and the 5-minute window, then returns the
// ref and decision in the body.
func (g *Gate) VerifyCallback(h nethttp.Header, body []byte, now time.Time) (string, adapter.ApprovalDecision, error) {
	bad := errors.New("approval callback is not valid")
	if len(g.o.Secret) == 0 {
		return "", adapter.ApprovalDecision{}, bad
	}
	ts := h.Get(TimestampHeader)
	n, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return "", adapter.ApprovalDecision{}, bad
	}
	if d := now.Sub(time.Unix(n, 0)); d > Window || d < -Window {
		return "", adapter.ApprovalDecision{}, errors.New("approval callback timestamp is outside the 5 minute window")
	}
	sig, ok := strings.CutPrefix(h.Get(SignatureHeader), "sha256=")
	if !ok {
		return "", adapter.ApprovalDecision{}, bad
	}
	got, err := hex.DecodeString(sig)
	if err != nil || !hmac.Equal(got, mac(g.o.Secret, ts, body)) {
		return "", adapter.ApprovalDecision{}, bad
	}
	var in struct {
		Ref     string `json:"ref"`
		State   string `json:"state"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &in); err != nil || in.Ref == "" {
		return "", adapter.ApprovalDecision{}, bad
	}
	st, err := parseState(in.State)
	if err != nil {
		return "", adapter.ApprovalDecision{}, bad
	}
	return in.Ref, adapter.ApprovalDecision{State: st, Message: in.Message}, nil
}
