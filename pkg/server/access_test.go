package server

import (
	"context"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	acchttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/access/http"
)

type fakeAcc string

func (a fakeAcc) Name() string { return string(a) }
func (fakeAcc) AdminKubeconfig(context.Context, adapter.ClusterInfo) ([]byte, error) {
	return nil, nil
}

func TestBuildAccess(t *testing.T) {
	cfg := []config.AccessProvider{
		{Name: "kms", Type: "http", URL: "https://acc.example.com", Token: "t"},
		{Name: "mine", Type: "private-acc"},
	}
	got, err := buildAccess(cfg, []adapter.ClusterAccessProvider{fakeAcc("inline")}, []adapter.ClusterAccessProvider{fakeAcc("private-acc"), fakeAcc("extra")})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got["kms"].(*acchttp.Provider); !ok {
		t.Errorf("kms = %T", got["kms"])
	}
	if got["mine"] != fakeAcc("private-acc") || got["inline"] == nil || got["extra"] == nil || got["private-acc"] == nil || len(got) != 5 {
		t.Errorf("providers = %v", got)
	}
	for name, c := range map[string]struct {
		cfg   []config.AccessProvider
		added []adapter.ClusterAccessProvider
		want  string
	}{
		"unknown type": {[]config.AccessProvider{{Name: "a", Type: "nope"}}, nil, "nope"},
		"two added":    {nil, []adapter.ClusterAccessProvider{fakeAcc("x"), fakeAcc("x")}, "x"},
		"added http":   {nil, []adapter.ClusterAccessProvider{fakeAcc("http")}, "http"},
		"bad url":      {[]config.AccessProvider{{Name: "a", Type: "http", URL: "ftp://x"}}, nil, "a"},
		"name taken":   {[]config.AccessProvider{{Name: "extra", Type: "http", URL: "https://x"}}, []adapter.ClusterAccessProvider{fakeAcc("extra")}, "extra"},
	} {
		if _, err := buildAccess(c.cfg, nil, c.added); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
}
