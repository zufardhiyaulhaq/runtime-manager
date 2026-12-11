package conformance

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// AuthFixture gives an Authenticator the requests the suite sends. Valid
// carries a good credential. Anonymous carries none. Invalid carries a
// credential the Authenticator must not accept. Subject is the subject the
// Authenticator must report for Valid.
type AuthFixture struct {
	Valid, Anonymous, Invalid func() *http.Request
	Subject                   string
}

// Authenticator checks an adapter.Authenticator.
func Authenticator(t *testing.T, a adapter.Authenticator, f AuthFixture) {
	t.Helper()
	t.Run("name", func(t *testing.T) { report(t, checkAuthName(a)) })
	t.Run("valid", func(t *testing.T) { report(t, checkAuthValid(a, f)) })
	t.Run("anonymous", func(t *testing.T) { report(t, checkAuthAnonymous(a, f)) })
	t.Run("invalid", func(t *testing.T) { report(t, checkAuthInvalid(a, f)) })
}

func checkAuthName(a adapter.Authenticator) error {
	if a.Name() == "" {
		return errors.New("Name() is empty")
	}
	return nil
}

func checkAuthValid(a adapter.Authenticator, f AuthFixture) error {
	p, ok, err := a.Authenticate(f.Valid())
	if err != nil {
		return fmt.Errorf("valid credential gave an error: %w", err)
	}
	if !ok {
		return errors.New("valid credential was not accepted (ok=false)")
	}
	if p.Subject != f.Subject {
		return fmt.Errorf("valid credential gave subject %q, want %q", p.Subject, f.Subject)
	}
	return nil
}

// checkAuthAnonymous: a request with no credential is "not mine". It is not
// an error, so the chain moves on to the next Authenticator.
func checkAuthAnonymous(a adapter.Authenticator, f AuthFixture) error {
	_, ok, err := a.Authenticate(f.Anonymous())
	if err != nil {
		return fmt.Errorf("anonymous request gave an error (want ok=false and no error): %w", err)
	}
	if ok {
		return errors.New("anonymous request was accepted")
	}
	return nil
}

func checkAuthInvalid(a adapter.Authenticator, f AuthFixture) error {
	// An error is allowed here. Acceptance is not.
	if _, ok, _ := a.Authenticate(f.Invalid()); ok {
		return errors.New("invalid credential was accepted")
	}
	return nil
}
