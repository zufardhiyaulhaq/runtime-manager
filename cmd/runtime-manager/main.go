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

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println(version)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "adapter-check" {
		os.Exit(adapterCheck(os.Args[2:], os.LookupEnv, os.Stdout, os.Stderr))
	}
	configPath := flag.String("config", "/etc/runtime-manager/config.yaml", "path to the config file")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := server.Run(ctx, *configPath, server.WithVersion(version)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
