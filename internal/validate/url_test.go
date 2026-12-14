package validate_test

import (
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/validate"
)

func TestURLs(t *testing.T) {
	const (
		noURL   = "URL with a host"
		noUser  = "must not hold a user or a password"
		noQuery = "must not hold a query or a fragment"
	)
	for _, c := range []struct{ in, http, proxy string }{ // "" means accepted
		{"https://api.example.com:6443", "", ""},
		{"http://10.0.0.10", "", ""},
		{"https://[2001:db8::1]:6443", "", ""},
		{"https://kubernetes.default.svc", "", ""},
		{"https://proxy.example.com/k8s/clusters/c-1", "", ""},
		{"HTTPS://api.example.com/", "", ""},
		{"socks5://10.0.0.10:1080", noURL, ""},
		{"ftp://CANARY.example.com", noURL, noURL},
		{"api.CANARY.example.com:6443", noURL, noURL},
		{"CANARY:pw@proxy.example.com:3128", noURL, noURL},
		{"", noURL, noURL},
		{"https://", noURL, noURL},
		{"https://:6443", noURL, noURL},
		{"https:CANARY@h", noURL, noURL},
		{"https://CANARY:p w@h", noURL, noURL},
		{"https://h:CANARY", noURL, noURL},
		{"https://CANARY:CANARY@h:3128", noUser, noUser},
		{"https://CANARY@h", noUser, noUser},
		{"https://@h", noUser, noUser},
		{"https://h/?token=CANARY", noQuery, noQuery},
		{"https://h?", noQuery, noQuery},
		{"https://h#CANARY", noQuery, noQuery},
		{"https://h#", noQuery, noQuery},
	} {
		for kind, got := range map[string]struct {
			err  error
			want string
		}{"HTTPURL": {validate.HTTPURL(c.in), c.http}, "ProxyURL": {validate.ProxyURL(c.in), c.proxy}} {
			switch {
			case got.want == "" && got.err != nil:
				t.Errorf("%s(%q) = %v, want it accepted", kind, c.in, got.err)
			case got.want != "" && (got.err == nil || !strings.Contains(got.err.Error(), got.want)):
				t.Errorf("%s(%q) = %v, want %q", kind, c.in, got.err, got.want)
			case got.err != nil && strings.Contains(got.err.Error(), "CANARY"):
				t.Errorf("%s(%q) shows the value: %v", kind, c.in, got.err)
			}
		}
	}
}

func TestEndpoint(t *testing.T) {
	const ok = "https://10.0.0.10:6443"
	for _, c := range []struct{ server, proxy, want string }{
		{ok, "", ""},
		{ok, "http://proxy.example.com:3128", ""},
		{"https://u:p@10.0.0.10", "", "server must not"},
		{ok, "http://u:p@proxy.example.com", "proxy_url must not"},
		{ok, "proxy.example.com:3128", "proxy_url must be"},
	} {
		err := validate.Endpoint(c.server, c.proxy)
		if (err == nil) != (c.want == "") || (err != nil && !strings.HasPrefix(err.Error(), c.want)) {
			t.Errorf("Endpoint(%q, %q) = %v, want %q", c.server, c.proxy, err, c.want)
		}
	}
}

func TestShownURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://10.0.0.10:6443":       "https://10.0.0.10:6443",
		"https://api.example.com/k8s/": "https://api.example.com/k8s/",
		"api.example.com:6443":         "api.example.com:6443",
		"":                             "",
		"https://CANARY:CANARY@10.0.0.10:6443/a%2Fb": "https://10.0.0.10:6443/a%2Fb",
		"https://CANARY@[2001:db8::1]:6443":          "https://[2001:db8::1]:6443",
		"https://10.0.0.10:6443?token=CANARY#CANARY": "https://10.0.0.10:6443",
		"https://CANARY:p w@h":                       "(not a valid URL)",
		"CANARY:CANARY@h:6443":                       "(not a valid URL)",
		"CANARY@h":                                   "(not a valid URL)",
	} {
		if got := validate.ShownURL(in); got != want {
			t.Errorf("ShownURL(%q) = %q, want %q", in, got, want)
		}
	}
}
