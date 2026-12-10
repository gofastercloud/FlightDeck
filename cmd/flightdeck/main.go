// Command flightdeck is the compatibility entrypoint delegating to internal/cli.
package main

import (
	"os"

	"github.com/gofastercloud/bordersquirrel/internal/cli"
)

// Version is injected at build time via -ldflags="-X main.Version=...".
var Version = "dev"

func main() {
	os.Exit(cli.Main(os.Args, Version))
}
