// Command addon-manager runs the API, the UI and the reconciler.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/zufardhiyaulhaq/addon-manager/internal/config"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println(version)
		return
	}
	configPath := flag.String("config", "/etc/addon-manager/config.yaml", "path to the config file")
	flag.Parse()
	if _, err := config.Load(*configPath); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Fprintln(os.Stderr, "addon-manager: server is not wired yet")
	os.Exit(1)
}
