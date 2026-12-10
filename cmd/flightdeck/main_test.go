package main

import (
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/cli"
)

func TestVersionDefault(t *testing.T) {
	if Version != "dev" {
		t.Fatalf("Version = %q, want %q", Version, "dev")
	}
}

func TestMainVersionExitCode(t *testing.T) {
	if code := cli.Main([]string{"flightdeck", "--version"}, "v1.2.3"); code != 0 {
		t.Fatalf("cli.Main(--version) = %d, want 0", code)
	}
}
