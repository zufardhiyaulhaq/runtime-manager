package conformance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// StrategyFixture gives a ClusterAuthStrategy what the suite needs. Input is a
// login that works. When the strategy needs a bootstrap kubeconfig, Input must
// carry it. BadConfig is an auth config the strategy must refuse; the suite
// uses it only when the strategy is an adapter.ConfigValidator.
type StrategyFixture struct {
	Input     adapter.LoginInput
	BadConfig json.RawMessage
	// SharedKept is needed for an adapter.TokenRotator or adapter.Cleaner. It
	// looks at the cluster of the fixture and returns an error when something
	// is gone that another cluster may use there (see adapter.LoginInput.Shared).
	// Put such a token on the cluster before the suite runs.
	SharedKept func() error
}

// loginTimeout is how long a Login may take on a cancelled context.
var loginTimeout = 5 * time.Second

// ClusterAuthStrategy checks an adapter.ClusterAuthStrategy.
func ClusterAuthStrategy(t *testing.T, s adapter.ClusterAuthStrategy, f StrategyFixture) {
	t.Helper()
	t.Run("name", func(t *testing.T) { report(t, checkStrategyName(s)) })
	t.Run("bad config", func(t *testing.T) { report(t, checkStrategyBadConfig(s, f)) })
	t.Run("login", func(t *testing.T) { report(t, checkStrategyLogin(s, f)) })
	t.Run("login twice", func(t *testing.T) { report(t, checkStrategyLoginTwice(s, f)) })
	t.Run("no bootstrap", func(t *testing.T) { report(t, checkStrategyNoBootstrap(s, f)) })
	t.Run("cancelled context", func(t *testing.T) { report(t, checkStrategyCancelled(s, f)) })
	t.Run("shared rotate", func(t *testing.T) { report(t, checkStrategySharedRotate(s, f)) })
	t.Run("shared cleanup", func(t *testing.T) { report(t, checkStrategySharedCleanup(s, f)) })
}

const sharedReason = "cluster conformance-other of ArgoCD instance a2 used the same API server then"

// checkStrategySharedRotate: a rotation on an API server that another live
// cluster uses keeps every token that the other cluster may log in with.
func checkStrategySharedRotate(s adapter.ClusterAuthStrategy, f StrategyFixture) error {
	r, ok := s.(adapter.TokenRotator)
	if !ok {
		return nil
	}
	if f.SharedKept == nil {
		return errors.New("the strategy is a TokenRotator, so StrategyFixture.SharedKept is needed")
	}
	in := f.Input
	in.Shared = sharedReason
	_, finish, err := r.Rotate(context.Background(), in)
	if err != nil {
		return fmt.Errorf("Rotate failed: %w", err)
	}
	if err := f.SharedKept(); err != nil {
		return fmt.Errorf("after Rotate, before finish: %w", err)
	}
	if _, err := finish(context.Background()); err != nil {
		return fmt.Errorf("finish failed: %w", err)
	}
	if err := f.SharedKept(); err != nil {
		return fmt.Errorf("after finish, with Shared set: %w", err)
	}
	return nil
}

// checkStrategySharedCleanup: the same for Cleanup, which also says why it kept
// something.
func checkStrategySharedCleanup(s adapter.ClusterAuthStrategy, f StrategyFixture) error {
	c, ok := s.(adapter.Cleaner)
	if !ok {
		return nil
	}
	if f.SharedKept == nil {
		return errors.New("the strategy is a Cleaner, so StrategyFixture.SharedKept is needed")
	}
	in := f.Input
	in.Shared = sharedReason
	err := c.Cleanup(context.Background(), in)
	if kerr := f.SharedKept(); kerr != nil {
		return fmt.Errorf("after Cleanup, with Shared set: %w", kerr)
	}
	if err == nil || !strings.Contains(err.Error(), sharedReason) {
		return fmt.Errorf("Cleanup with Shared set must say what it kept and why, got: %v", err)
	}
	return nil
}

func checkStrategyName(s adapter.ClusterAuthStrategy) error {
	if s.Name() == "" {
		return errors.New("Name() is empty")
	}
	return nil
}

// checkStrategyBadConfig runs only for a ConfigValidator with a BadConfig.
func checkStrategyBadConfig(s adapter.ClusterAuthStrategy, f StrategyFixture) error {
	v, ok := s.(adapter.ConfigValidator)
	if !ok || len(f.BadConfig) == 0 {
		return nil
	}
	if err := v.ValidateConfig(f.BadConfig); err == nil {
		return errors.New("ValidateConfig accepted the bad config")
	}
	return nil
}

// checkStrategyLogin: Login must give a config that carries a credential:
// a bearer token, a client certificate with its key, an exec provider
// config, or an AWS auth config. A config with only a CA, a server name or
// a proxy URL logs in as nobody, so it fails. ClusterConfig has no server
// field, so the cluster address is not checked here; the core sets it.
func checkStrategyLogin(s adapter.ClusterAuthStrategy, f StrategyFixture) error {
	return loginOnce(s, f.Input)
}

func loginOnce(s adapter.ClusterAuthStrategy, in adapter.LoginInput) error {
	cfg, err := s.Login(context.Background(), in)
	if err != nil {
		return fmt.Errorf("Login failed: %w", err)
	}
	if !hasCredential(cfg) {
		return errors.New("Login returned a config with no credential (no bearer token, no client certificate and key, no exec provider config, no AWS auth config)")
	}
	return nil
}

// hasCredential reports whether cfg carries something ArgoCD can log in
// with.
func hasCredential(cfg argocd.ClusterConfig) bool {
	set := func(raw []byte) bool { s := strings.TrimSpace(string(raw)); return s != "" && s != "null" }
	tls := cfg.TLSClientConfig
	return cfg.BearerToken != "" ||
		(len(tls.CertData) > 0 && len(tls.KeyData) > 0) ||
		set(cfg.ExecProviderConfig) || set(cfg.AWSAuthConfig)
}

// checkStrategyLoginTwice: Login must be safe to repeat.
func checkStrategyLoginTwice(s adapter.ClusterAuthStrategy, f StrategyFixture) error {
	if err := loginOnce(s, f.Input); err != nil {
		return fmt.Errorf("first login: %w", err)
	}
	if err := loginOnce(s, f.Input); err != nil {
		return fmt.Errorf("second login: %w", err)
	}
	return nil
}

// checkStrategyNoBootstrap: a strategy that does not need a bootstrap
// kubeconfig must log in without one.
func checkStrategyNoBootstrap(s adapter.ClusterAuthStrategy, f StrategyFixture) error {
	if s.NeedsBootstrap() {
		return nil
	}
	in := f.Input
	in.Kubeconfig = nil
	if err := loginOnce(s, in); err != nil {
		return fmt.Errorf("NeedsBootstrap is false but login without a kubeconfig failed: %w", err)
	}
	return nil
}

// checkStrategyCancelled: Login must return soon when the context is already
// cancelled. A strategy that does no I/O may still succeed; an error is fine
// too. What is wrong is to hang.
func checkStrategyCancelled(s adapter.ClusterAuthStrategy, f StrategyFixture) error {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = s.Login(ctx, f.Input)
	}()
	select {
	case <-done:
		return nil
	case <-time.After(loginTimeout):
		return fmt.Errorf("Login did not return within %s on a cancelled context", loginTimeout)
	}
}
