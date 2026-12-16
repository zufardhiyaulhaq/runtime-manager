package adaptercheck

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	gatehttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/approval/http"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/events/webhook"
)

func checkEvents(ctx context.Context, c *checker) error {
	if len(c.o.Secret) == 0 {
		return errors.New("events needs --secret-env: the secret that signs the events")
	}
	client := c.client(webhook.Timeout)
	good, err := webhook.New(webhook.Options{Name: name, URL: c.o.URL, Secret: c.o.Secret, Client: client})
	if err != nil {
		return errors.New(webhookText(err))
	}
	otherSecret := make([]byte, 32)
	_, _ = rand.Read(otherSecret) // it never fails
	forged, err := webhook.New(webhook.Options{Name: name, URL: c.o.URL, Secret: otherSecret, Client: client})
	if err != nil {
		return errors.New(webhookText(err))
	}
	oldClient := *client
	oldClient.Transport = &signedAt{base: client.Transport, secret: c.o.Secret, at: c.now().Add(-10 * time.Minute)}
	old, err := webhook.New(webhook.Options{Name: name, URL: c.o.URL, Secret: c.o.Secret, Client: &oldClient})
	if err != nil {
		return errors.New(webhookText(err))
	}

	e := c.testEvent()
	if !c.result("signed", taken(good.Send(ctx, e))) {
		// A service that refuses every event would pass the last 2.
		c.skip("needs signed", "repeat", "bad-signature", "old-timestamp")
		return nil
	}
	// The server sends an event again after 10 seconds or more, so with a new
	// timestamp and a new signature. Timestamps are in seconds.
	pause(ctx, time.Until(time.Now().Truncate(time.Second).Add(time.Second+time.Millisecond)))
	c.result("repeat", taken(good.Send(ctx, e)))

	// A new id for each, so that the service does not drop it as a repeat.
	c.result("bad-signature", c.refused(forged.Send(ctx, c.testEvent()),
		"an event with a bad signature, so anybody can send it events"))
	c.result("old-timestamp", c.refused(old.Send(ctx, c.testEvent()),
		"an event with a timestamp of 10 minutes ago, so an old call can be sent again"))
	return nil
}

func (c *checker) testEvent() adapter.Event {
	return adapter.Event{
		ID: randomUUID(), Type: "adapter.check", Time: c.now().UTC(),
		Subject: adapter.EventSubject{Kind: "adapter_check", Key: name},
		Data:    json.RawMessage(`{"message":"test event from runtime-manager adapter-check"}`),
	}
}

func (c *checker) now() time.Time {
	if c.o.Now != nil {
		return c.o.Now()
	}
	return time.Now()
}

// taken checks the answer to a good event. err is the error of the sink.
func taken(err error) []string {
	if err != nil {
		return []string{webhookText(err)}
	}
	return nil
}

// refused checks the answer to a bad event, which what describes. Any status
// other than 2xx refuses it, but no answer at all does not.
func (c *checker) refused(err error, what string) []string {
	switch {
	case err == nil:
		return []string{fmt.Sprintf("the service answered %d to %s", c.status, what)}
	case c.status == 0:
		return []string{"the service must answer with an error status, such as 401: " + webhookText(err)}
	}
	return nil
}

// webhookText gives an error of the sink. It names the URL without a user, a
// query or a fragment, and holds no secret.
func webhookText(err error) string {
	return strings.TrimPrefix(err.Error(), fmt.Sprintf("webhook %q: ", name))
}

// signedAt signs each call of a sink again, for the time at. The sink itself
// always signs for now.
type signedAt struct {
	base   http.RoundTripper
	secret []byte
	at     time.Time
}

func (s *signedAt) RoundTrip(r *http.Request) (*http.Response, error) {
	b, err := r.GetBody()
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(b)
	if err != nil {
		return nil, err
	}
	r = r.Clone(r.Context())
	// The event webhook uses the scheme of the approval callback.
	ts, sig := gatehttp.Sign(s.secret, s.at, body)
	r.Header.Set(webhook.TimestampHeader, ts)
	r.Header.Set(webhook.SignatureHeader, sig)
	return s.base.RoundTrip(r)
}
