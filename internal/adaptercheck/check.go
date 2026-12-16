// Package adaptercheck runs the command adapter-check. It calls a service
// that an outside team built and says where it breaks its contract
// (api/adapters).
//
// The calls go through the real client of each kind, and the same functions
// as in the server check the data. So a PASS means that runtime-manager works
// with the service.
package adaptercheck

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/adaptercontract"
)

// Options says which service to check, and how.
type Options struct {
	// URL is the url in the config of runtime-manager.
	URL string
	// Token is sent as a bearer token when it is not empty.
	Token string
	// Secret signs the test events.
	Secret []byte
	// Request is the body of an access call, for a cluster that the service
	// knows.
	Request []byte
	// CreateTicket allows the check of an approval gate to open a ticket.
	CreateTicket bool
	// Wait is how long to wait for a decision on that ticket.
	Wait time.Duration
	// Client is optional. Its Timeout is the limit of one call. When it is 0,
	// the limit is the one of the server.
	Client *http.Client
	// Now is time.Now when nil.
	Now func() time.Time
}

// kinds holds the checks of each kind. One returns an error only when it
// cannot start.
var kinds = map[string]func(context.Context, *checker) error{
	"access":    checkAccess,
	"approval":  checkApproval,
	"catalog":   checkCatalog,
	"events":    checkEvents,
	"inventory": checkInventory,
}

// Run checks the service of one kind and writes one line for each check:
// PASS, FAIL or SKIP. failed is true when a check failed. err means that the
// run could not start. Neither the output nor err holds a token, a secret, a
// kubeconfig or the body of an answer.
func Run(ctx context.Context, kind string, o Options, out io.Writer) (failed bool, err error) {
	check, ok := kinds[kind]
	if !ok {
		return false, fmt.Errorf("unknown kind, use one of: %s", strings.Join(slices.Sorted(maps.Keys(kinds)), ", "))
	}
	// A broken contract file is our mistake, not a FAIL of the service.
	if _, err := adaptercontract.Load(kind); err != nil {
		return false, errors.New(adaptercontract.Clean(err))
	}
	if strings.ContainsFunc(o.Token, func(r rune) bool { return (r < 0x20 && r != '\t') || r == 0x7f }) {
		return false, errors.New("the token holds a control character, such as a newline at its end")
	}
	c := &checker{kind: kind, o: o, out: out}
	if err := check(ctx, c); err != nil {
		return false, err
	}
	return c.failed, nil
}

const (
	// name is the name of the adapter in the config, as its client sees it.
	name = "adapter-check"
	// missing is a cluster that the service does not know.
	missing = "adapter-check-missing"
	// maxBody is how much of an answer the clients of inventory and access read.
	maxBody = 8 << 20
	// maxReasons is how many reasons one FAIL line gives.
	maxReasons = 10
)

// randomUUID is a new id for a test ticket or a test event: a random UUID, as
// the server sends.
func randomUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // it never fails
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// pause waits for d, or until ctx ends.
func pause(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// checker is one run.
type checker struct {
	kind   string
	o      Options
	out    io.Writer
	failed bool

	// The last answer, as the client read it.
	status  int // 0 when there was none
	body    []byte
	callErr error // why there was no answer, or only a part of it
}

// result writes the line of a check, and reports whether it passed: it has no
// reasons against it.
func (c *checker) result(check string, reasons []string) bool {
	if len(reasons) == 0 {
		fmt.Fprintf(c.out, "PASS %s\n", check)
		return true
	}
	c.failed = true
	more := ""
	if n := len(reasons) - maxReasons; n > 0 {
		reasons, more = reasons[:maxReasons], fmt.Sprintf("; and %d more", n)
	}
	shown := make([]string, len(reasons))
	for i, r := range reasons {
		shown[i] = cut(c.redact(r))
	}
	fmt.Fprintf(c.out, "FAIL %s: %s%s\n", check, strings.Join(shown, "; "), more)
	return false
}

func (c *checker) skip(reason string, checks ...string) {
	for _, check := range checks {
		fmt.Fprintf(c.out, "SKIP %s: %s\n", check, reason)
	}
}

// quote gives a text of the service in quotes, and at most n characters of it.
// The token goes first: a cut could leave a part of it that redact does not
// know.
func (c *checker) quote(s string, n int) string {
	r := []rune(c.redact(s))
	return strconv.Quote(string(r[:min(len(r), n)]))
}

// secrets gives what the output must not hold.
func (c *checker) secrets() []string { return []string{c.o.Token, string(c.o.Secret)} }

// redact puts *** in place of each part of the token or the secret in s: a
// service can send them back in a name. 12 characters count as a part, because
// a message can hold a name that is cut.
func (c *checker) redact(s string) string {
	var texts []string
	for _, t := range c.secrets() {
		quoted := strconv.Quote(t)
		texts = append(texts, t, quoted[1:len(quoted)-1])
	}
	hide := make([]bool, len(s))
	for _, t := range texts {
		n := min(len(t), 12)
		for i := 0; n > 0 && i+n <= len(t); i++ {
			for from := 0; ; {
				at := strings.Index(s[from:], t[i:i+n])
				if at < 0 {
					break
				}
				from += at
				for j := range n {
					hide[from+j] = true
				}
				from++
			}
		}
	}
	var b strings.Builder
	for i := range len(s) {
		switch {
		case !hide[i]:
			b.WriteByte(s[i])
		case i == 0 || !hide[i-1]:
			b.WriteString("***")
		}
	}
	return b.String()
}

// cut makes a long text short. The end stays, because it says what is wrong.
func cut(s string) string {
	r := []rune(s)
	if len(r) <= 400 {
		return s
	}
	return string(r[:150]) + " ... " + string(r[len(r)-200:])
}

// client is the HTTP client for the adapter. It works as the default client
// of the adapter does, and c sees each answer. limit is the time limit of the
// adapter.
func (c *checker) client(limit time.Duration) *http.Client {
	var hc http.Client
	if c.o.Client != nil {
		hc = *c.o.Client
	}
	if hc.Timeout == 0 {
		hc.Timeout = limit
	}
	base := hc.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	hc.Transport = &recorder{c: c, base: base, limit: hc.Timeout}
	return &hc
}

// recorder keeps each answer in c, and gives errors that hold no text of the
// service.
type recorder struct {
	c     *checker
	base  http.RoundTripper
	limit time.Duration
	end   time.Time // when the time of the call is over
}

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	r.c.status, r.c.body, r.c.callErr = 0, nil, nil
	r.end, _ = req.Context().Deadline() // from the Timeout of the client
	resp, err := r.base.RoundTrip(req)
	if err != nil {
		r.c.callErr = r.clean(err)
		return nil, r.c.callErr
	}
	r.c.status = resp.StatusCode
	// Without it the client follows no redirect, and makes no error that
	// quotes it.
	resp.Header.Del("Location")
	resp.Body = &recordedBody{ReadCloser: resp.Body, r: r}
	return resp, nil
}

type recordedBody struct {
	io.ReadCloser
	r *recorder
}

func (b *recordedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.r.c.body = append(b.r.c.body, p[:n]...)
	if err != nil && err != io.EOF {
		err = b.r.clean(err)
		b.r.c.callErr = err
	}
	return n, err
}

// callError is why a call gave no answer. It is a net.Error, because the
// catalog client shows only the errors that it knows.
type callError string

func (e callError) Error() string { return string(e) }
func (callError) Timeout() bool   { return false }
func (callError) Temporary() bool { return false }

// clean gives err as a text without a text of the service: net/http quotes a
// bad status line or header, and the service may echo the token there.
func (r *recorder) clean(err error) error {
	var (
		netErr  net.Error
		certErr *tls.CertificateVerificationError
	)
	switch {
	// At the end of the time, net/http gives one of a few errors, and some of
	// them do not say that it is a timeout.
	case !r.end.IsZero() && !time.Now().Before(r.end), errors.As(err, &netErr) && netErr.Timeout():
		return callError(fmt.Sprintf("no full answer in time, the limit is %s", r.limit))
	case errors.As(err, &certErr):
		return callError("the TLS certificate is not accepted: " + r.c.quote(certErr.Err.Error(), 300))
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return callError("the connection closed before the end of the answer")
	case errors.Is(err, http.ErrSchemeMismatch), errors.Is(err, context.Canceled), errors.As(err, &netErr):
		return callError(err.Error())
	}
	return callError("the answer is not a good HTTP answer")
}

// text gives an error of the client of the adapter. It names the URL without
// a user, a query or a fragment, and holds no body.
func (c *checker) text(err error) string {
	return c.hideCutToken(strings.TrimPrefix(err.Error(), fmt.Sprintf("%s http %q: ", c.kind, name)))
}

// quotedText is a text in quotes in the error of a client.
var quotedText = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)

// hideCutToken hides the start of a token at the end of a cut name in s, the
// error of a client. The catalog client itself cuts a name to 100 characters
// and puts it in quotes, so quote comes too late for it. Whole tokens go
// first: the end of a whole token can look like the start of a cut one, and
// without that end redact would not know the token.
func (c *checker) hideCutToken(s string) string {
	return quotedText.ReplaceAllStringFunc(s, func(q string) string {
		name, err := strconv.Unquote(q)
		if err != nil || utf8.RuneCountInString(name) != 100 {
			return q
		}
		name = c.redact(name)
		for _, t := range c.secrets() {
			for n := min(len(t)-1, len(name)); n > 0; n-- {
				if strings.HasSuffix(name, t[:n]) {
					return strconv.Quote(name[:len(name)-n] + "***")
				}
			}
		}
		return strconv.Quote(name)
	})
}

// answer gives what is wrong with the last answer of an inventory or an access
// provider. err is the error of the client. The path is one of the contract.
func (c *checker) answer(err error, method, path string) []string {
	if c.status/100 == 2 {
		if lines, isJSON := c.schema(method, path); len(lines) > 0 {
			return lines
		} else if err != nil && !isJSON {
			url, _, _ := strings.Cut(c.text(err), ": ")
			switch {
			case c.callErr != nil:
				return []string{url + ": " + c.callErr.Error()}
			case len(c.body) >= maxBody:
				return []string{url + ": the answer is larger than 8 MiB"}
			}
		}
	}
	if err != nil {
		return []string{c.text(err)}
	}
	return nil
}

// schema checks the last answer against the contract. Like all the clients, it
// reads any 2xx as 200 and does not look at the Content-Type. It reads only the
// first JSON value, as the clients of inventory and access do. The gate and the
// catalog client refuse text after it, so their error must count too.
func (c *checker) schema(method, path string) (lines []string, isJSON bool) {
	var v json.RawMessage
	if err := json.NewDecoder(bytes.NewReader(c.body)).Decode(&v); err != nil {
		return nil, false
	}
	return clean(adaptercontract.ValidateResponse(c.kind, contractCall(method, path), http.StatusOK,
		http.Header{"Content-Type": {"application/json"}}, v)), true
}

// contractCall is a call as a contract file has it: its path is relative to
// the url in the config.
func contractCall(method, path string) *http.Request {
	r, err := http.NewRequest(method, "http://adapter.example.com"+path, nil)
	if err != nil {
		panic(err) // both are constants
	}
	r.Header.Set("Content-Type", "application/json")
	return r
}

// clean gives each problem of an error of adaptercontract.
func clean(err error) []string {
	if err == nil {
		return nil
	}
	return strings.Split(adaptercontract.Clean(err), "\n")
}

// notFound checks the answer for a cluster that does not exist. unknown is
// the error of the client for a 404.
func (c *checker) notFound(err, unknown error) {
	var reasons []string
	switch {
	case errors.Is(err, unknown):
	case c.status != 0:
		reasons = []string{fmt.Sprintf("the service answered %d for a cluster that it does not know, want 404", c.status)}
	default:
		reasons = []string{c.text(err)}
	}
	c.result("not-found", reasons)
}
