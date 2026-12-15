package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/adaptercheck"
)

const adapterCheckUsage = `Check a service that you built for runtime-manager against its contract.

Usage:
  runtime-manager adapter-check KIND --url URL [flags]

KIND is inventory, access, approval, events or catalog.

Flags:
  --url URL            The url that you set in the config of runtime-manager.
                       Every kind needs it.
  --token-env NAME     The environment variable that holds the bearer token.
                       For every kind except events, when your service wants a
                       token.
  --request FILE       A JSON file with the request body for a cluster that your
                       service knows: {"cluster": {...}}. access needs it.
  --secret-env NAME    The environment variable that holds the secret for the
                       signature. events needs it.
  --create-ticket      Allow the check to open one test ticket. approval needs it.
  --wait DURATION      How long to wait for a decision on the test ticket, for
                       example 5m. Only for approval. Approve or reject the
                       ticket in your service during this time.

Run it against a test instance of your service:
  access     It gets a real admin kubeconfig from your service. It stays in
             memory only, and it is not used to call the cluster.
  approval   It opens exactly one ticket, of the kind install for the cluster
             adapter-check. It does not close the ticket.
  events     It sends exactly 4 events of the type adapter.check: 2 good ones,
             one with a bad signature and one with an old timestamp. When your
             service does not take the first one, it sends no other.

Each check writes one line: PASS, FAIL with the reason, or SKIP. No line holds a
token, a secret, a kubeconfig or the body of an answer.

Exit codes: 0 when no check failed, 1 when a check failed, 2 when the command is
wrong and no check ran.
`

// fromEnv reads the environment variable name, which flag gave. An empty name
// gives an empty value. A user can write "$TOKEN" in place of TOKEN, so the
// error never shows a name that is not a variable.
func fromEnv(flag, name string, env func(string) (string, bool)) (string, error) {
	if name == "" {
		return "", nil
	}
	v, ok := env(name)
	switch {
	case !ok:
		return "", fmt.Errorf("%s: that environment variable is not set (the flag takes the name of a variable, not its value)", flag)
	case v == "":
		return "", fmt.Errorf("%s: environment variable %s is empty", flag, name)
	}
	return v, nil
}

// adapterCheck runs the command adapter-check with the arguments after its
// name, and gives the exit code. env reads an environment variable.
func adapterCheck(args []string, env func(string) (string, bool), out, errOut io.Writer) int {
	usageError := func(format string, a ...any) int {
		fmt.Fprintf(errOut, "adapter-check: "+format+"\nSee: runtime-manager adapter-check -h\n", a...)
		return 2
	}
	var kind string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		kind, args = args[0], args[1:]
	}

	var o adaptercheck.Options
	fs := flag.NewFlagSet("adapter-check", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // the errors and the help are written here
	fs.StringVar(&o.URL, "url", "", "")
	tokenEnv := fs.String("token-env", "", "")
	secretEnv := fs.String("secret-env", "", "")
	request := fs.String("request", "", "")
	fs.BoolVar(&o.CreateTicket, "create-ticket", false, "")
	fs.DurationVar(&o.Wait, "wait", 0, "")
	err := fs.Parse(args)
	switch {
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprint(out, adapterCheckUsage)
		return 0
	case err != nil:
		return usageError("%v", err)
	case kind == "":
		fmt.Fprint(errOut, adapterCheckUsage)
		return 2
	case fs.NArg() > 0:
		return usageError("unexpected argument %q", fs.Arg(0))
	case o.URL == "":
		return usageError("--url is required")
	}

	if o.Token, err = fromEnv("--token-env", *tokenEnv, env); err != nil {
		return usageError("%v", err)
	}
	secret, err := fromEnv("--secret-env", *secretEnv, env)
	if err != nil {
		return usageError("%v", err)
	}
	o.Secret = []byte(secret)
	if *request != "" {
		if o.Request, err = os.ReadFile(*request); err != nil {
			return usageError("--request: %v", err)
		}
	}
	failed, err := adaptercheck.Run(context.Background(), kind, o, out)
	switch {
	case err != nil:
		return usageError("%v", err)
	case failed:
		return 1
	}
	return 0
}
