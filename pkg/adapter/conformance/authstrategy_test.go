package conformance

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// fakeStrategy is a configurable strategy. validate is nil for a strategy
// without ConfigValidator, so two types are used.
type fakeStrategy struct {
	name      string
	bootstrap bool
	login     func(ctx context.Context, in adapter.LoginInput) (argocd.ClusterConfig, error)
}

func (s fakeStrategy) Name() string         { return s.name }
func (s fakeStrategy) NeedsBootstrap() bool { return s.bootstrap }
func (s fakeStrategy) Login(ctx context.Context, in adapter.LoginInput) (argocd.ClusterConfig, error) {
	return s.login(ctx, in)
}

type validating struct {
	fakeStrategy
	validate func(json.RawMessage) error
}

func (s validating) ValidateConfig(c json.RawMessage) error { return s.validate(c) }

func okLogin(context.Context, adapter.LoginInput) (argocd.ClusterConfig, error) {
	return argocd.ClusterConfig{BearerToken: "t"}, nil
}

var stratFix = StrategyFixture{
	Input:     adapter.LoginInput{Cluster: adapter.ClusterInfo{Name: "c1", Endpoint: adapter.Endpoint{Server: "https://10.0.0.1:6443"}}},
	BadConfig: json.RawMessage(`{"nope":1}`),
}

func goodStrategy() validating {
	return validating{
		fakeStrategy: fakeStrategy{name: "good", login: okLogin},
		validate: func(c json.RawMessage) error {
			if len(c) > 0 {
				return adapter.ErrBadConfig
			}
			return nil
		},
	}
}

func TestStrategyChecksPassOnGoodStrategy(t *testing.T) {
	s := goodStrategy()
	for name, err := range map[string]error{
		"name": checkStrategyName(s), "bad config": checkStrategyBadConfig(s, stratFix),
		"login": checkStrategyLogin(s, stratFix), "twice": checkStrategyLoginTwice(s, stratFix),
		"no bootstrap": checkStrategyNoBootstrap(s, stratFix), "cancelled": checkStrategyCancelled(s, stratFix),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestStrategyChecksCatchBrokenStrategies(t *testing.T) {
	loginN := func(n int) func(context.Context, adapter.LoginInput) (argocd.ClusterConfig, error) {
		calls := 0
		return func(context.Context, adapter.LoginInput) (argocd.ClusterConfig, error) {
			calls++
			if calls > n {
				return argocd.ClusterConfig{}, errors.New("second login failed")
			}
			return argocd.ClusterConfig{BearerToken: "t"}, nil
		}
	}
	needsKubeconfig := func(_ context.Context, in adapter.LoginInput) (argocd.ClusterConfig, error) {
		if in.Kubeconfig == nil {
			return argocd.ClusterConfig{}, errors.New("needs a kubeconfig")
		}
		return argocd.ClusterConfig{BearerToken: "t"}, nil
	}
	hang := func(context.Context, adapter.LoginInput) (argocd.ClusterConfig, error) {
		time.Sleep(time.Second)
		return argocd.ClusterConfig{BearerToken: "t"}, nil
	}
	old := loginTimeout
	loginTimeout = 50 * time.Millisecond
	defer func() { loginTimeout = old }()

	cases := []struct {
		name  string
		check func() error
	}{
		{"empty name", func() error { return checkStrategyName(fakeStrategy{login: okLogin}) }},
		{"accepts bad config", func() error {
			s := goodStrategy()
			s.validate = func(json.RawMessage) error { return nil }
			return checkStrategyBadConfig(s, stratFix)
		}},
		{"login fails", func() error {
			return checkStrategyLogin(fakeStrategy{name: "x", login: func(context.Context, adapter.LoginInput) (argocd.ClusterConfig, error) {
				return argocd.ClusterConfig{}, errors.New("no")
			}}, stratFix)
		}},
		{"login gives empty config", func() error {
			return checkStrategyLogin(fakeStrategy{name: "x", login: func(context.Context, adapter.LoginInput) (argocd.ClusterConfig, error) {
				return argocd.ClusterConfig{}, nil
			}}, stratFix)
		}},
		{"login gives only a proxy URL", func() error {
			return checkStrategyLogin(fakeStrategy{name: "x", login: func(context.Context, adapter.LoginInput) (argocd.ClusterConfig, error) {
				return argocd.ClusterConfig{ProxyURL: "http://proxy.example.com:3128"}, nil
			}}, stratFix)
		}},
		{"login gives a cert without a key", func() error {
			return checkStrategyLogin(fakeStrategy{name: "x", login: func(context.Context, adapter.LoginInput) (argocd.ClusterConfig, error) {
				return argocd.ClusterConfig{TLSClientConfig: argocd.TLSClientConfig{CAData: []byte("ca"), CertData: []byte("cert")}}, nil
			}}, stratFix)
		}},
		{"login gives a null exec config", func() error {
			return checkStrategyLogin(fakeStrategy{name: "x", login: func(context.Context, adapter.LoginInput) (argocd.ClusterConfig, error) {
				return argocd.ClusterConfig{ExecProviderConfig: json.RawMessage("null")}, nil
			}}, stratFix)
		}},
		{"second login fails", func() error {
			return checkStrategyLoginTwice(fakeStrategy{name: "x", login: loginN(1)}, stratFix)
		}},
		{"no bootstrap but needs kubeconfig", func() error {
			return checkStrategyNoBootstrap(fakeStrategy{name: "x", login: needsKubeconfig}, stratFix)
		}},
		{"login hangs on cancelled context", func() error {
			return checkStrategyCancelled(fakeStrategy{name: "x", login: hang}, stratFix)
		}},
	}
	for _, c := range cases {
		if err := c.check(); err == nil {
			t.Errorf("%s: check returned no error", c.name)
		}
	}
}

func TestClusterAuthStrategySuiteRunsOnGoodStrategy(t *testing.T) {
	ClusterAuthStrategy(t, goodStrategy(), stratFix)
}

// Each kind of credential passes the login check.
func TestStrategyLoginCheckAcceptsEachCredential(t *testing.T) {
	for name, cfg := range map[string]argocd.ClusterConfig{
		"bearer token": {BearerToken: "t"},
		"client cert":  {TLSClientConfig: argocd.TLSClientConfig{CertData: []byte("cert"), KeyData: []byte("key")}},
		"exec":         {ExecProviderConfig: json.RawMessage(`{"command":"x"}`)},
		"aws":          {AWSAuthConfig: json.RawMessage(`{"clusterName":"c1"}`)},
	} {
		s := fakeStrategy{name: "x", login: func(context.Context, adapter.LoginInput) (argocd.ClusterConfig, error) { return cfg, nil }}
		if err := checkStrategyLogin(s, stratFix); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// rotating is a strategy whose cluster is a set of tokens. "old" has no mark of
// a cluster.
type rotating struct {
	fakeStrategy
	tokens  map[string]bool
	careful bool // keeps "old" while Shared is set
	silent  bool // Cleanup does not say what it kept
}

func newRotating(careful, silent bool) (*rotating, StrategyFixture) {
	s := &rotating{fakeStrategy: fakeStrategy{name: "rotating", login: okLogin}, tokens: map[string]bool{"old": true}, careful: careful, silent: silent}
	f := stratFix
	f.SharedKept = func() error {
		if !s.tokens["old"] {
			return errors.New("the token old is gone")
		}
		return nil
	}
	return s, f
}

func (s *rotating) drop(in adapter.LoginInput) (kept []string) {
	if s.careful && in.Shared != "" {
		return []string{"old"}
	}
	delete(s.tokens, "old")
	return nil
}

func (s *rotating) Rotate(_ context.Context, in adapter.LoginInput) (argocd.ClusterConfig, adapter.FinishRotation, error) {
	return argocd.ClusterConfig{BearerToken: "new"}, func(context.Context) ([]string, error) { return s.drop(in), nil }, nil
}

func (s *rotating) Cleanup(_ context.Context, in adapter.LoginInput) error {
	if kept := s.drop(in); len(kept) > 0 && !s.silent {
		return errors.New("kept old: " + in.Shared)
	}
	return nil
}

func TestStrategySharedChecks(t *testing.T) {
	s, f := newRotating(true, false)
	if err := checkStrategySharedRotate(s, f); err != nil {
		t.Errorf("rotate of a careful strategy: %v", err)
	}
	if err := checkStrategySharedCleanup(s, f); err != nil {
		t.Errorf("cleanup of a careful strategy: %v", err)
	}
	s, f = newRotating(false, false)
	if err := checkStrategySharedRotate(s, f); err == nil {
		t.Error("a rotate that deletes the token of another cluster passed")
	}
	s, f = newRotating(false, false)
	if err := checkStrategySharedCleanup(s, f); err == nil {
		t.Error("a cleanup that deletes the token of another cluster passed")
	}
	s, f = newRotating(true, true)
	if err := checkStrategySharedCleanup(s, f); err == nil {
		t.Error("a cleanup that does not say what it kept passed")
	}
	// A strategy that can rotate or clean up must come with the check.
	s, f = newRotating(true, false)
	f.SharedKept = nil
	if checkStrategySharedRotate(s, f) == nil || checkStrategySharedCleanup(s, f) == nil {
		t.Error("a fixture without SharedKept passed")
	}
	if err := checkStrategySharedRotate(goodStrategy(), stratFix); err != nil {
		t.Errorf("a strategy without rotation: %v", err)
	}
}
