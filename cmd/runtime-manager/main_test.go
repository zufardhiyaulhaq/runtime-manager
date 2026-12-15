package main

import (
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The help names the subcommands. The flags of the server stay as they are.
func TestServerFlags(t *testing.T) {
	var out strings.Builder
	flags := func() (*flag.FlagSet, *string) {
		fs := flag.NewFlagSet("runtime-manager", flag.ContinueOnError)
		fs.SetOutput(&out)
		return fs, serverFlags(fs)
	}
	fs, _ := flags()
	if err := fs.Parse([]string{"-h"}); err != flag.ErrHelp {
		t.Errorf("-h: err = %v, want flag.ErrHelp", err)
	}
	for _, want := range []string{"runtime-manager version", "runtime-manager adapter-check", "-config", "/etc/runtime-manager/config.yaml"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the help has no %q:\n%s", want, out.String())
		}
	}
	for want, args := range map[string][]string{
		"/etc/runtime-manager/config.yaml": nil,
		"a.yaml":                           {"-config", "a.yaml"},
		"b.yaml":                           {"--config=b.yaml", "word"},
	} {
		fs, config := flags()
		if err := fs.Parse(args); err != nil || *config != want {
			t.Errorf("%v: config = %q, err = %v, want %q", args, *config, err, want)
		}
	}
}

func TestAdapterCheckCommand(t *testing.T) {
	var auth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = append(auth, r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/good/clusters":
			_, _ = io.WriteString(w, `{"clusters":[]}`)
		case "/bad/clusters":
			_, _ = io.WriteString(w, `{}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "request.json")
	if err := os.WriteFile(file, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := func(name string) (string, bool) {
		v, ok := map[string]string{"TOKEN": "tok-1", "LONGNAMEWITHNOUNDERSCORE": "tok-2", "EMPTY_VAR": ""}[name]
		return v, ok
	}
	const notSet = ": that environment variable is not set (the flag takes the name of a variable, not its value)"

	for name, c := range map[string]struct {
		args        []string
		exit        int
		out, errOut string // a part of it; "" means that it is empty
	}{
		"good":             {[]string{"inventory", "--url", srv.URL + "/good", "--token-env", "TOKEN"}, 0, "PASS list\n", ""},
		"bad":              {[]string{"inventory", "--url", srv.URL + "/bad"}, 1, "FAIL list: /clusters: required\n", ""},
		"request file":     {[]string{"access", "--url", srv.URL, "--request", file}, 1, "FAIL request: /cluster: required\n", ""},
		"unknown kind":     {[]string{"dns", "--url", srv.URL}, 2, "", "unknown kind, use one of: access, approval, catalog, events, inventory"},
		"no kind":          {nil, 2, "", "Usage:"},
		"flag first":       {[]string{"--url", srv.URL, "inventory"}, 2, "", "Usage:"},
		"2 kinds":          {[]string{"inventory", "--url", srv.URL, "access"}, 2, "", "unexpected argument"},
		"no url":           {[]string{"inventory"}, 2, "", "--url"},
		"unknown flag":     {[]string{"inventory", "--urls", "x"}, 2, "", "unknown flag"},
		"empty token env":  {[]string{"inventory", "--url", srv.URL, "--token-env", "EMPTY_VAR"}, 2, "", "--token-env: environment variable EMPTY_VAR is empty"},
		"empty secret env": {[]string{"events", "--url", srv.URL, "--secret-env", "EMPTY_VAR"}, 2, "", "--secret-env: environment variable EMPTY_VAR is empty"},
		// "$TOKEN" in place of TOKEN. A token can look like a name.
		"token as name":            {[]string{"inventory", "--url", srv.URL, "--token-env", "abc.SECRET-1"}, 2, "", "--token-env" + notSet},
		"secret as name":           {[]string{"inventory", "--url", srv.URL, "--secret-env", "SECRET+/="}, 2, "", "--secret-env" + notSet},
		"token with an underscore": {[]string{"inventory", "--url", srv.URL, "--token-env", "ghp_SECRET0123"}, 2, "", "--token-env" + notSet},
		"long name is allowed":     {[]string{"inventory", "--url", srv.URL + "/good", "--token-env", "LONGNAMEWITHNOUNDERSCORE"}, 0, "PASS list\n", ""},
		"approval with no ticket":  {[]string{"approval", "--url", srv.URL}, 2, "", "--create-ticket"},
		"approval":                 {[]string{"approval", "--url", srv.URL, "--create-ticket", "--wait", "1s"}, 1, "SKIP decision: needs request\n", ""},
		"events with no secret":    {[]string{"events", "--url", srv.URL}, 2, "", "--secret-env"},
		"events":                   {[]string{"events", "--url", srv.URL, "--secret-env", "TOKEN"}, 1, "FAIL signed: ", ""},
		"no request":               {[]string{"access", "--url", srv.URL}, 2, "", "--request"},
		"no such file":             {[]string{"access", "--url", srv.URL, "--request", file + "x"}, 2, "", "--request: no such file"},
		// A shell gives 2 words for $TOKEN when the token has a space. No usage
		// error repeats what the user typed.
		"token in 2 words":     {[]string{"inventory", "--url", srv.URL, "--token-env", "Bearer", "SECRET"}, 2, "", "unexpected argument"},
		"token as a kind":      {[]string{"SECRET", "--url", srv.URL}, 2, "", "unknown kind"},
		"token as a flag":      {[]string{"inventory", "-SECRET"}, 2, "", "unknown flag"},
		"token as a bad flag":  {[]string{"inventory", "---SECRET"}, 2, "", "unknown flag"},
		"token as a bad flag=": {[]string{"inventory", "-=SECRET"}, 2, "", "unknown flag"},
		"token as --wait":      {[]string{"approval", "--wait", "SECRET"}, 2, "", "--wait: not a duration"},
		"token as a bool":      {[]string{"approval", "--create-ticket=SECRET"}, 2, "", "--create-ticket takes no value"},
		"token as a file":      {[]string{"access", "--url", srv.URL, "--request", "/SECRET/x"}, 2, "", "--request: no such file"},
		"no value":             {[]string{"inventory", "--url"}, 2, "", "flag needs an argument: -url"},
		// An unset variable in quotes.
		"empty token name":  {[]string{"inventory", "--url", srv.URL, "--token-env", ""}, 2, "", "--token-env: the flag is given with an empty name"},
		"empty secret name": {[]string{"approval", "--url", srv.URL, "--create-ticket", "--secret-env="}, 2, "", "--secret-env: the flag is given with an empty name"},
		"zero --wait":       {[]string{"approval", "--url", srv.URL, "--create-ticket", "--wait", "0s"}, 2, "", "--wait must be more than 0"},
		"negative --wait":   {[]string{"approval", "--url", srv.URL, "--create-ticket", "--wait", "-5m"}, 2, "", "--wait must be more than 0"},
		"help":              {[]string{"-h"}, 0, "--create-ticket", ""},
		"help of a kind":    {[]string{"inventory", "-h"}, 0, "--secret-env", ""},
	} {
		t.Run(name, func(t *testing.T) {
			auth = nil
			var out, errOut strings.Builder
			if got := adapterCheck(c.args, env, &out, &errOut); got != c.exit {
				t.Errorf("exit = %d, want %d", got, c.exit)
			}
			for _, s := range []struct{ what, got, want string }{{"stdout", out.String(), c.out}, {"stderr", errOut.String(), c.errOut}} {
				if !strings.Contains(s.got, s.want) || (s.want == "") != (s.got == "") {
					t.Errorf("%s = %q, want %q in it", s.what, s.got, s.want)
				}
			}
			if strings.Contains(errOut.String(), "SECRET") {
				t.Errorf("stderr shows the value: %s", errOut.String())
			}
			if name == "good" && (len(auth) == 0 || auth[0] != "Bearer tok-1") {
				t.Errorf("Authorization = %q", auth)
			}
			if c.exit == 2 && len(auth) != 0 {
				t.Errorf("a usage error made %d calls", len(auth))
			}
		})
	}
}
