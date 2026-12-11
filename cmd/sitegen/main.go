package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/gofastercloud/bordersquirrel/internal/sitegen"
)

func main() {
	rootDir := flag.String("root", ".", "repository root directory")
	siteDir := flag.String("site", "site", "static site source directory")
	outDir := flag.String("out", "_site", "output directory for generated site")
	flag.Parse()

	cfg := sitegen.Config{
		RootDir: *rootDir,
		SiteDir: *siteDir,
		OutDir:  *outDir,
	}
	if err := sitegen.Build(cfg); err != nil {
		fmt.Fprintf(os.Stderr, "sitegen: %v\n", err)
		os.Exit(1)
	}
}
