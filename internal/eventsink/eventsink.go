// Package eventsink knows the places that events go to: the sinks of the server config,
// and the webhooks that an admin added through the API. The config wins when both have
// a name. The leader asks for them at the start of each pass, so a change needs no
// restart.
package eventsink

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"sort"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/events/webhook"
)

const (
	// MinSecret is the least number of characters of the secret of a webhook.
	MinSecret = 16
	// TestType is the type of a test event.
	TestType = "adapter.check"
	// maxTests is how many tests run at the same time on this replica.
	maxTests = 3
)

// ErrTestBusy means that this replica already runs maxTests tests.
var ErrTestBusy = errors.New("other tests run now; try again when they are done")

// NotTakenError is a test event that the service did not take. Its text is for the user.
type NotTakenError struct{ Err error }

func (e *NotTakenError) Error() string { return e.Err.Error() }
func (e *NotTakenError) Unwrap() error { return e.Err }

// Configured is a sink of the server config.
type Configured struct {
	Sink  adapter.EventSink
	Type  string
	URL   string
	Types []string
}

// Service knows the sinks of the config and of the database.
type Service struct {
	Store *store.Store
	// Config has the sinks of the server config by name.
	Config map[string]Configured
	// Creds has the secrets of the webhooks in the database.
	Creds adapter.CredentialStore
	// Log is slog.Default when nil.
	Log *slog.Logger

	// tests counts the tests that run now.
	tests atomic.Int32
}

// Status is one row of GET /v1/event-sinks.
type Status struct {
	Name string `json:"name"`
	// Type is webhook, or the name of a sink that a private build added.
	Type string `json:"type"`
	// ManagedIn is config or api.
	ManagedIn string `json:"managed_in"`
	// Hidden is a webhook of the API that gets nothing, because the config has a sink
	// with its name.
	Hidden bool   `json:"hidden"`
	URL    string `json:"url"`
	// Types are prefixes of event types. None means every event.
	Types         []string   `json:"types"`
	Pending       int        `json:"pending"`
	Dead          int        `json:"dead"`
	Failing       bool       `json:"failing"`
	LastError     string     `json:"last_error"`
	LastDelivered *time.Time `json:"last_delivered"`
}

func (s *Service) log() *slog.Logger {
	if s.Log == nil {
		return slog.Default()
	}
	return s.Log
}

// InConfig reports whether the config has a sink of this name.
func (s *Service) InConfig(name string) bool {
	_, ok := s.Config[name]
	return ok
}

// Filters are the sinks of the config with the types that each one wants.
func (s *Service) Filters() []store.SinkFilter {
	out := make([]store.SinkFilter, 0, len(s.Config))
	for n, c := range s.Config {
		out = append(out, store.SinkFilter{Name: n, Types: c.Types})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Sinks returns every sink that gets events, by name. A webhook whose secret cannot be
// read is there too, and each send to it fails, so its events wait and the others go on.
func (s *Service) Sinks(ctx context.Context) (map[string]adapter.EventSink, error) {
	rows, err := s.Store.ListEventSinks(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]adapter.EventSink, len(s.Config)+len(rows))
	for _, r := range rows {
		if !s.InConfig(r.Name) {
			out[r.Name] = s.build(ctx, r)
		}
	}
	for n, c := range s.Config {
		out[n] = c.Sink
	}
	return out, nil
}

// build makes the sink of a row.
func (s *Service) build(ctx context.Context, r store.EventSink) adapter.EventSink {
	secret, err := s.Creds.Get(ctx, r.SecretRef)
	if err != nil {
		// An edit can replace the secret between the 2 reads.
		now, rerr := s.Store.GetEventSink(ctx, r.Name)
		if rerr == nil && now.SecretRef != r.SecretRef {
			r = now
			secret, err = s.Creds.Get(ctx, r.SecretRef)
		}
	}
	if err != nil {
		s.log().Warn("events: cannot read the stored secret", "sink", r.Name, "err", err)
		return broken{r.Name, errors.New("cannot read the stored secret; when this stays, enter it again")} // the UI shows it, so no ref
	}
	w, err := webhook.New(webhook.Options{Name: r.Name, URL: r.URL, Secret: secret})
	if err != nil {
		return broken{r.Name, err}
	}
	return w
}

// broken is a webhook that cannot send.
type broken struct {
	name string
	err  error
}

func (b broken) Name() string                              { return b.name }
func (b broken) Send(context.Context, adapter.Event) error { return b.err }

// Statuses lists every sink by name. A hidden one comes after the one that hides it.
func (s *Service) Statuses(ctx context.Context) ([]Status, error) {
	rows, err := s.Store.ListEventSinks(ctx)
	if err != nil {
		return nil, err
	}
	stats, err := s.Store.SinkStats(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Status, 0, len(s.Config)+len(rows))
	for n, c := range s.Config {
		st := Status{Name: n, Type: c.Type, ManagedIn: "config", URL: shownURL(c.URL), Types: c.Types}
		out = append(out, st.with(stats[n]))
	}
	for _, r := range rows {
		out = append(out, s.StatusOf(r, stats[r.Name]))
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return !out[i].Hidden && out[j].Hidden
	})
	return out, nil
}

// StatusOf is the status of a webhook of the API. A hidden one has no deliveries: the
// ones with its name are of the config.
func (s *Service) StatusOf(r store.EventSink, stat store.SinkStat) Status {
	st := Status{Name: r.Name, Type: "webhook", ManagedIn: "api", Hidden: s.InConfig(r.Name), URL: r.URL, Types: r.Types}
	if st.Hidden {
		stat = store.SinkStat{}
	}
	return st.with(stat)
}

func (st Status) with(s store.SinkStat) Status {
	st.Pending, st.Dead, st.Failing, st.LastDelivered = s.Pending, s.Dead, s.Failing, s.LastDelivered
	st.LastError = noPrefix(st.Name, s.LastError)
	if st.Types == nil {
		st.Types = []string{}
	}
	return st
}

// WarnHidden logs each webhook of the API that the config hides. It runs once at the
// start of the server.
func (s *Service) WarnHidden(ctx context.Context) {
	rows, err := s.Store.ListEventSinks(ctx)
	if err != nil {
		s.log().Warn("events: cannot read the webhooks", "err", err)
		return
	}
	for _, r := range rows {
		if s.InConfig(r.Name) {
			s.log().Warn("events: a webhook of the API is not used, because the server config has a sink with the same name; delete one of them", "sink", r.Name)
		}
	}
}

// Spec describes a webhook of the API.
type Spec struct {
	Name, URL, Secret string
	Types             []string
}

// Check applies the rules for a webhook that comes from the API, and removes a "/" at
// the end of the URL. It does not check the name, and it checks the secret only when
// there is one. The error is for the user, and never holds the secret or the URL.
func (s *Spec) Check() error {
	if s.URL == "" {
		return errors.New("url is required")
	}
	u, err := url.Parse(s.URL)
	switch {
	case err != nil || (u.Scheme != "http" && u.Scheme != "https"):
		return errors.New("url must start with http:// or https://")
	case u.Hostname() == "":
		return errors.New("url needs a host")
	case u.User != nil:
		return errors.New("url must not hold a user or password")
	}
	if s.Secret != "" {
		if utf8.RuneCountInString(s.Secret) < MinSecret {
			return fmt.Errorf("secret needs at least %d characters", MinSecret)
		}
		if strings.ContainsFunc(s.Secret, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return errors.New("secret holds a control character, such as a newline at its end")
		}
	}
	s.URL = strings.TrimRight(s.URL, "/")
	return CheckTypes(s.Types)
}

// TestResult is the answer of a service that took a test event.
type TestResult struct {
	Status int `json:"status"`
}

// Test sends one signed test event to a webhook and saves nothing. A service that does
// not take it gives a NotTakenError. Check the spec first.
func (s *Service) Test(ctx context.Context, spec Spec) (TestResult, error) {
	defer s.tests.Add(-1)
	if s.tests.Add(1) > maxTests {
		return TestResult{}, ErrTestBusy
	}
	w, err := webhook.New(webhook.Options{Name: spec.Name, URL: spec.URL, Secret: []byte(spec.Secret)})
	if err != nil {
		return TestResult{}, &NotTakenError{errors.New(noPrefix(spec.Name, err.Error()))}
	}
	code, err := w.Post(ctx, adapter.Event{
		ID: newID(), Type: TestType, Time: time.Now().UTC(),
		Subject: adapter.EventSubject{Kind: "adapter_check", Key: spec.Name},
		Data:    json.RawMessage(`{"message":"test event from runtime-manager"}`),
	})
	if err != nil {
		if ctx.Err() != nil {
			return TestResult{}, ctx.Err()
		}
		return TestResult{}, &NotTakenError{errors.New(noPrefix(spec.Name, err.Error()))}
	}
	return TestResult{Status: code}, nil
}

// noPrefix is the text of an error of a webhook without its start, the name, which the
// user knows.
func noPrefix(name, msg string) string {
	return strings.TrimPrefix(msg, fmt.Sprintf("webhook %q: ", name))
}

// newID is a random UUID, the form of the id of every event.
func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // it never fails
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// shownURL is a URL of the config without a login or a query. The UI shows it.
func shownURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	u.User, u.RawQuery, u.ForceQuery, u.Fragment = nil, "", false, ""
	return u.String()
}
