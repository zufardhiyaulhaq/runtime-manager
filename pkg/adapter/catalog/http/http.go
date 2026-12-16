// Package http is the built-in catalog source for any service that speaks a
// small HTTP protocol. api/adapters/catalog.yaml describes it.
//
//	GET <url>/catalog?since=<revision>  ->  {revision, addons: [{name, ...,
//	                                           versions: [...], overlays: [...]}]}
//
// since is the revision that runtime-manager has; it is left out when there
// is none. When the revision of the answer equals since, nothing changed and
// the list is not read.
//
// When a token is set, each call sends "Authorization: Bearer <token>".
//
// The source turns the JSON into the files that a git source gives, one for
// each addon, version and overlay, and keeps every field. The core parses,
// checks and applies them, so a bad field breaks only its own addon. An answer
// fails as a whole when it cannot become a list of files, or when a JSON
// reader would change it with no error (see checkBody).
package http

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	nethttp "net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	rmotel "github.com/zufardhiyaulhaq/runtime-manager/internal/otel"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/catalog/internal/limit"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/internal/safeurl"
)

// Timeout is the limit of one Fetch when Options.Client is nil.
const Timeout = time.Minute

// MaxBody is the largest answer in bytes that Fetch reads.
const MaxBody = 32 << 20

// Options configures a Source.
type Options struct {
	Name string
	// URL is http://host/... or https://host/... . A trailing "/" is
	// trimmed. It may not hold a user, a password, a query or a fragment.
	URL string
	// Token is sent as a bearer token when it is not empty.
	Token string
	// Client is optional. The default has a 1 minute timeout and does not
	// follow redirects, so the token never goes to another URL.
	Client *nethttp.Client
}

// Source reads the catalog from one URL. It keeps no state between fetches,
// so Fetch is safe to call from more than one goroutine at a time.
type Source struct {
	o   Options
	url string // scheme://host/path only, for errors
}

// New checks the options and makes a source. It does not call the service.
// Its errors never hold the token or the URL.
func New(o Options) (*Source, error) {
	if o.Name == "" {
		return nil, errors.New("catalog http: a source needs a name")
	}
	fail := func(msg string) (*Source, error) {
		return nil, fmt.Errorf("catalog http %q: %s", o.Name, msg)
	}
	u, err := url.Parse(o.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return fail("url must start with http:// or https:// and have a host")
	}
	if u.User != nil {
		return fail("url must not hold a user or password; give the token with token_env")
	}
	// The parsed URL does not show a "#" with nothing after it.
	if u.RawQuery != "" || u.ForceQuery || strings.Contains(o.URL, "#") {
		return fail("url must not hold a query or a fragment")
	}
	if strings.ContainsFunc(o.Token, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return fail("the token holds a control character, such as a newline at its end")
	}
	o.URL = strings.TrimRight(o.URL, "/")
	if o.Client == nil {
		o.Client = &nethttp.Client{
			Transport:     rmotel.Transport(nil),
			Timeout:       Timeout,
			CheckRedirect: func(*nethttp.Request, []*nethttp.Request) error { return nethttp.ErrUseLastResponse },
		}
	}
	return &Source{o: o, url: safeurl.Shown(u)}, nil
}

// Name is the configured name.
func (s *Source) Name() string { return s.o.Name }

// Fetch asks the service for the catalog. When its revision equals since, it
// returns changed == false and no files.
func (s *Source) Fetch(ctx context.Context, since string) (adapter.CatalogSnapshot, bool, error) {
	body, err := s.get(ctx, since)
	if err == nil {
		var snap adapter.CatalogSnapshot
		var changed bool
		if snap, changed, err = ToSnapshot(body, since); err == nil {
			return snap, changed, nil
		}
	}
	return adapter.CatalogSnapshot{}, false, fmt.Errorf("catalog http %q: GET %s/catalog: %w", s.o.Name, s.url, err)
}

// get reads the body of the answer. Its errors hold no text of the answer.
func (s *Source) get(ctx context.Context, since string) ([]byte, error) {
	target := s.o.URL + "/catalog"
	if since != "" {
		target += "?" + url.Values{"since": {since}}.Encode()
	}
	req, err := nethttp.NewRequestWithContext(ctx, nethttp.MethodGet, target, nil)
	if err != nil {
		return nil, errors.New("cannot make the request")
	}
	req.Header.Set("Accept", "application/json")
	if s.o.Token != "" {
		req.Header.Set("Authorization", "Bearer "+s.o.Token)
	}
	resp, err := s.o.Client.Do(req)
	if err != nil {
		return nil, cause(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, fmt.Errorf("the service answered %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxBody+1))
	if err != nil {
		return nil, cause(err)
	}
	if len(body) > MaxBody {
		return nil, fmt.Errorf("the answer is larger than %d bytes", MaxBody)
	}
	return body, nil
}

// cause gives an error of the http client without the URL and without text of
// the service. net/http quotes a bad status line or Location header, and the
// service may echo the token there, so only known errors are kept.
func cause(err error) error {
	var ue *url.Error // it repeats the URL
	if errors.As(err, &ue) {
		err = ue.Err
	}
	var (
		netErr  net.Error // also a timeout
		certErr *tls.CertificateVerificationError
	)
	if errors.Is(err, context.Canceled) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, nethttp.ErrSchemeMismatch) || errors.As(err, &netErr) || errors.As(err, &certErr) {
		return err
	}
	return errors.New("the answer is not a good HTTP answer")
}

// object is a JSON object. Its fields stay as they came.
type object = map[string]json.RawMessage

// ToSnapshot turns the body of an answer into a snapshot. When its revision
// equals since, changed is false and the list is only checked as JSON. An answer that
// breaks a rule for the whole answer is an error. The error names the addon
// and the rule, and holds no other value.
func ToSnapshot(body []byte, since string) (snap adapter.CatalogSnapshot, changed bool, err error) {
	var top object
	if err := json.Unmarshal(body, &top); err != nil || top == nil {
		return adapter.CatalogSnapshot{}, false, errors.New("the answer is not a JSON object")
	}
	count, err := checkBody(body)
	if err != nil {
		return adapter.CatalogSnapshot{}, false, err
	}
	rev, err := text(top, "revision")
	if err != nil {
		return adapter.CatalogSnapshot{}, false, fmt.Errorf("the answer %w", err)
	}
	if rev == since {
		return adapter.CatalogSnapshot{Revision: rev}, false, nil
	}
	addons, err := list(top, "addons")
	switch {
	case err != nil:
		return adapter.CatalogSnapshot{}, false, fmt.Errorf("the answer: %w", err)
	case addons == nil:
		return adapter.CatalogSnapshot{}, false, errors.New(`the answer has a new revision but no "addons" list`)
	case len(addons) == 0:
		return adapter.CatalogSnapshot{}, false, errors.New(`the "addons" list is empty`)
	case count > limit.Files:
		return adapter.CatalogSnapshot{}, false, fmt.Errorf("the answer has %d addons, versions and overlays; the limit is %d", count, limit.Files)
	}
	items, err := named("addon", "name", addons)
	if err != nil {
		return adapter.CatalogSnapshot{}, false, err
	}
	var files []adapter.CatalogFile
	for _, a := range items {
		more, err := addonFiles(a)
		if err != nil {
			return adapter.CatalogSnapshot{}, false, fmt.Errorf("addon %.100q: %w", a.name, err)
		}
		files = append(files, more...)
	}
	return adapter.CatalogSnapshot{Revision: rev, Files: files}, true, nil
}

// addonFiles gives the files of one addon.
func addonFiles(a item) ([]adapter.CatalogFile, error) {
	dir := "addons/" + a.name + "/"
	files := []adapter.CatalogFile{{Path: dir + "addon.yaml"}}
	for _, part := range []struct{ field, what, key string }{
		{"versions", "version", "version"},
		{"overlays", "overlay", "name"},
	} {
		raw, err := list(a.fields, part.field)
		if err != nil {
			return nil, err
		}
		if raw == nil {
			// Not "none": the sync removes what is not in the list, and a
			// service whose query failed may send null.
			return nil, fmt.Errorf("has no %q list; an empty list means none", part.field)
		}
		delete(a.fields, part.field)
		items, err := named(part.what, part.key, raw)
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			files = append(files, adapter.CatalogFile{Path: dir + part.field + "/" + it.name + ".yaml", Data: fileData(it.fields)})
		}
	}
	files[0].Data = fileData(a.fields)
	return files, nil
}

// item is one addon, version or overlay.
type item struct {
	name   string
	fields object
}

// named reads the objects of a list. key is the field with the name, which
// becomes a part of a file path, so it must be a path segment and be there
// only once. what is the word for an object in an error.
func named(what, key string, raw []json.RawMessage) ([]item, error) {
	out, seen := make([]item, 0, len(raw)), map[string]bool{}
	for i, r := range raw {
		var fields object
		if err := json.Unmarshal(r, &fields); err != nil || fields == nil {
			return nil, fmt.Errorf("%s %d of the list is not a JSON object", what, i+1)
		}
		name, err := text(fields, key)
		if err != nil {
			return nil, fmt.Errorf("%s %d of the list %w", what, i+1, err)
		}
		if name == "." || name == ".." || strings.Contains(name, "/") {
			return nil, fmt.Errorf(`%s %d of the list has the %q %.100q; it must not hold "/" and must not be "." or ".."`, what, i+1, key, name)
		}
		if seen[name] {
			return nil, fmt.Errorf("%s %.100q is in the list twice", what, name)
		}
		seen[name] = true
		out = append(out, item{name: name, fields: fields})
	}
	return out, nil
}

// text reads a string that must be there and not be empty. A NUL character is
// refused: no file name can hold it, and the database cannot store it.
func text(o object, key string) (string, error) {
	raw, ok := o[key]
	if !ok {
		return "", fmt.Errorf("has no %q", key)
	}
	var s *string
	if err := json.Unmarshal(raw, &s); err != nil || s == nil {
		return "", fmt.Errorf("has a %q that is not a string", key)
	}
	if *s == "" {
		return "", fmt.Errorf("has an empty %q", key)
	}
	if strings.Contains(*s, "\x00") {
		return "", fmt.Errorf("has a %q with a NUL character", key)
	}
	return *s, nil
}

// list reads a list. It is nil when it is not there or null.
func list(o object, key string) ([]json.RawMessage, error) {
	raw, ok := o[key]
	if !ok {
		return nil, nil
	}
	var l []json.RawMessage
	if err := json.Unmarshal(raw, &l); err != nil {
		return nil, fmt.Errorf("%q is not a list", key)
	}
	return l, nil
}

// fileData writes the fields as the JSON of a file. The core reads a file as
// YAML, and YAML does not read every JSON text the same way: it refuses the
// escape \/ and an emoji written as 2 \u escapes, and it changes some control
// characters. So the JSON is written again, with only what YAML reads the
// same.
func fileData(fields object) []byte {
	raw, _ := json.Marshal(fields) // each field is JSON that was read already
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // keeps the digits
	var v map[string]any
	_ = dec.Decode(&v)
	if why := unusable(v); why != "" {
		// With this one field in place of the file, the core refuses the
		// file. So only this addon is broken, and its error says why.
		return []byte(`{"` + why + `":null}`)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)

	out := make([]byte, 0, buf.Len())
	for _, r := range buf.String() {
		if r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == 0xfeff || r == 0xfffe || r == 0xffff {
			out = fmt.Appendf(out, `\u%04x`, r)
		} else {
			out = utf8.AppendRune(out, r)
		}
	}
	return out
}

// unusable says why the core cannot take a JSON value that is correct, or
// gives "". YAML reads a number that does not fit a 64-bit float as a string.
// The database cannot store a NUL character, and an error of the core that
// quotes one could not be stored with the status of the sync.
func unusable(v any) string {
	switch v := v.(type) {
	case string:
		if strings.Contains(v, "\x00") {
			return "a NUL character is in a key or a value"
		}
	case json.Number:
		if _, err := v.Float64(); err != nil {
			return "a number does not fit a 64-bit float"
		}
	case []any:
		for _, e := range v {
			if why := unusable(e); why != "" {
				return why
			}
		}
	case map[string]any:
		// In a fixed order: a new reason at each fetch would write an event.
		for _, k := range slices.Sorted(maps.Keys(v)) {
			if why := cmp.Or(unusable(k), unusable(v[k])); why != "" {
				return why
			}
		}
	}
	return ""
}
