package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"time"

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
  approval   It opens one ticket, of the kind install for the cluster
             adapter-check. A service that fails the check same-ref opens 2. It
             does not close them.
  events     It sends exactly 4 events of the type adapter.check: 2 good ones,
             one with a bad signature and one with an old timestamp. When your
             service does not take the first one, it sends no other.

Each check writes one line: PASS, FAIL with the reason, or SKIP. No line holds a
token, a secret, a kubeconfig or the body of an answer.

Exit codes: 0 when no check failed, 1 when a check failed, 2 when the command is
wrong and no check ran.
`

// flagError gives an error of the flag package without what the user typed: it
// can be a token.
func flagError(err error) string {
	switch msg := err.Error(); {
	case strings.HasPrefix(msg, "flag needs an argument: "): // and the name of one of our flags
		return msg
	case strings.HasPrefix(msg, "invalid boolean value "): // there is only one
		return "--create-ticket takes no value"
	}
	return "unknown flag"
}

// fileError says why a file cannot be read, without its path.
func fileError(err error) string {
	var pe *fs.PathError
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "no such file"
	case errors.As(err, &pe):
		return pe.Err.Error()
	}
	return "the file cannot be read"
}

// fromEnv reads the environment variable name, which flag gave. A user can
// write "$TOKEN" in place of TOKEN, so the error never shows a name that is not
// a variable.
func fromEnv(flag, name string, env func(string) (string, bool)) (string, error) {
	v, ok := env(name)
	switch {
	case name == "":
		return "", fmt.Errorf("%s: the flag is given with an empty name", flag)
	case !ok:
		return "", fmt.Errorf("%s: that environment variable is not set (the flag takes the name of a variable, not its value)", flag)
	case v == "":
		return "", fmt.Errorf("%s: environment variable %s is empty", flag, name)
	}
	return v, nil
}

// adapterCheck runs the command adapter-check with the arguments after its
// name, and gives the exit code. env reads an environment variable. No usage
// error repeats a value that the user typed, because it can be a token.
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
	flags := flag.NewFlagSet("adapter-check", flag.ContinueOnError)
	flags.SetOutput(io.Discard) // the errors and the help are written here
	flags.StringVar(&o.URL, "url", "", "")
	tokenEnv := flags.String("token-env", "", "")
	secretEnv := flags.String("secret-env", "", "")
	request := flags.String("request", "", "")
	flags.BoolVar(&o.CreateTicket, "create-ticket", false, "")
	wait := flags.String("wait", "", "")
	err := flags.Parse(args)
	given := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { given[f.Name] = true })
	switch {
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprint(out, adapterCheckUsage)
		return 0
	case err != nil:
		return usageError("%s", flagError(err))
	case kind == "":
		fmt.Fprint(errOut, adapterCheckUsage)
		return 2
	case flags.NArg() > 0:
		return usageError("unexpected argument: the kind comes first, then only flags")
	}
	if given["wait"] {
		if o.Wait, err = time.ParseDuration(*wait); err != nil {
			return usageError("--wait: not a duration, use for example 5m")
		}
		if o.Wait <= 0 {
			return usageError("--wait must be more than 0")
		}
	}
	if o.URL == "" {
		return usageError("--url is required")
	}

	if given["token-env"] {
		if o.Token, err = fromEnv("--token-env", *tokenEnv, env); err != nil {
			return usageError("%v", err)
		}
	}
	if given["secret-env"] {
		secret, err := fromEnv("--secret-env", *secretEnv, env)
		if err != nil {
			return usageError("%v", err)
		}
		o.Secret = []byte(secret)
	}
	if *request != "" {
		if o.Request, err = os.ReadFile(*request); err != nil {
			return usageError("--request: %s", fileError(err))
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
