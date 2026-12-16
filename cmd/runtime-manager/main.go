// Command runtime-manager runs the API, the UI and the reconciler.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/server"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = `Run the API, the UI and the reconciler of runtime-manager.

Usage:
  runtime-manager [flags]              Start the server.
  runtime-manager version              Print the version.
  runtime-manager adapter-check KIND   Check a service that you built for
                                       runtime-manager. See adapter-check -h.

Flags:
`

// serverFlags adds the flags of the server and the help to fs.
func serverFlags(fs *flag.FlagSet) (configPath *string) {
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), usage)
		fs.PrintDefaults()
	}
	return fs.String("config", "/etc/runtime-manager/config.yaml", "path to the config file")
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println(version)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "adapter-check" {
		os.Exit(adapterCheck(os.Args[2:], os.LookupEnv, os.Stdout, os.Stderr))
	}
	configPath := serverFlags(flag.CommandLine)
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := server.Run(ctx, *configPath, server.WithVersion(version)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
