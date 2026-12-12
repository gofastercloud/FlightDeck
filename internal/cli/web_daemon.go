package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

const (
	webLaunchdLabel  = "dev.bordersquirrel.web"
	webSystemdUnit   = "bordersquirrel-web.service"
	webLegacyLabel   = "dev.flightdeck.web"
	webLegacySystemd = "flightdeck-web.service"
)

// DaemonOptions configures installation, removal, or rendering of an OS service unit.
type DaemonOptions = bsq.DaemonOptions

// LaunchdPlistPath returns ~/Library/LaunchAgents/dev.bordersquirrel.web.plist.
func LaunchdPlistPath(home string) string {
	return bsq.LaunchdPlistPath(home, webLaunchdLabel)
}

// SystemdUnitPath returns $XDG_CONFIG_HOME/systemd/user/bordersquirrel-web.service
// or ~/.config/systemd/user/bordersquirrel-web.service.
func SystemdUnitPath(home, xdgConfigHome string) string {
	return bsq.SystemdUnitPath(home, xdgConfigHome, webSystemdUnit)
}

// WebDaemonSpec returns the canonical DaemonSpec for `bsq web serve`,
// optionally persisting the configured biometric gate mode.
func WebDaemonSpec(biometric string) bsq.DaemonSpec {
	args := []string{"web", "serve"}
	var env map[string]string
	if mode := strings.TrimSpace(biometric); mode != "" {
		args = append(args, "--biometric", mode)
		env = map[string]string{bsq.EnvWebBiometric: mode}
	}
	return bsq.DaemonSpec{
		Label:              webLaunchdLabel,
		LegacyLabels:       []string{webLegacyLabel},
		SystemdUnit:        webSystemdUnit,
		LegacySystemdUnits: []string{webLegacySystemd},
		Description:        "BorderSquirrel Web Console",
		Args:               args,
		LogFile:            "web.log",
		Restart:            "always",
		RestartSec:         3,
		Env:                env,
	}
}

// PrintDaemon writes the generated launchd plist or systemd unit to stdout.
func PrintDaemon(opts DaemonOptions) error {
	return PrintDaemonWithBiometric(opts, "")
}

// PrintDaemonWithBiometric writes the generated web daemon unit with optional biometric persistence.
func PrintDaemonWithBiometric(opts DaemonOptions, biometric string) error {
	return bsq.PrintDaemon(WebDaemonSpec(biometric), opts)
}

// InstallDaemon writes the OS service unit and enables/starts it via the platform service manager.
func InstallDaemon(ctx context.Context, opts DaemonOptions) error {
	return InstallDaemonWithBiometric(ctx, opts, "")
}

// InstallDaemonWithBiometric writes and starts the web daemon unit with optional biometric persistence.
func InstallDaemonWithBiometric(ctx context.Context, opts DaemonOptions, biometric string) error {
	return bsq.InstallDaemon(ctx, WebDaemonSpec(biometric), opts)
}

// UninstallDaemon stops and removes the OS service unit without deleting VAPID or subscription state.
func UninstallDaemon(ctx context.Context, opts DaemonOptions) error {
	return bsq.UninstallDaemon(ctx, WebDaemonSpec(""), opts)
}

func runWebDaemon(args []string, stdout, stderr io.Writer, deps webRuntimeDeps) int {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}

	var posAction string
	if len(args) > 0 {
		switch args[0] {
		case "print", "install", "uninstall":
			posAction = args[0]
			args = args[1:]
		case "-h", "--help", "help":
			fmt.Fprintln(stdout, "Usage: bsq web daemon <print|install|uninstall> [--biometric off|approvals|destructive]")
			return 0
		}
	}

	fs := flag.NewFlagSet("web daemon", flag.ContinueOnError)
	fs.SetOutput(stderr)
	installFlag := fs.Bool("install", false, "install and start the OS service unit")
	uninstallFlag := fs.Bool("uninstall", false, "stop and remove the OS service unit")
	printFlag := fs.Bool("print", false, "print the generated service unit without installing")
	biometricFlag := fs.String("biometric", "", "WebAuthn biometric gate mode: off, approvals, or destructive")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	if fs.NArg() > 0 {
		if posAction == "" && fs.NArg() == 1 {
			switch fs.Arg(0) {
			case "print", "install", "uninstall":
				posAction = fs.Arg(0)
			default:
				fmt.Fprintf(stderr, "bsq web daemon: unknown action %q (expected print, install, or uninstall)\n", fs.Arg(0))
				return 2
			}
		} else {
			fmt.Fprintf(stderr, "bsq web daemon: unexpected arguments %v\n", fs.Args())
			return 2
		}
	}

	action := posAction
	modeCount := 0
	if posAction != "" {
		modeCount++
	}
	for _, item := range []struct {
		set  bool
		name string
	}{
		{*installFlag, "install"},
		{*uninstallFlag, "uninstall"},
		{*printFlag, "print"},
	} {
		if item.set {
			modeCount++
			action = item.name
		}
	}
	if modeCount != 1 {
		fmt.Fprintln(stderr, "bsq web daemon: specify exactly one of print|install|uninstall (or --print|--install|--uninstall)")
		return 2
	}

	var opts DaemonOptions
	if deps.DaemonOpts != nil {
		opts = *deps.DaemonOpts
	}
	if opts.Stdout == nil {
		opts.Stdout = stdout
	}
	if opts.Runner == nil && deps.Runner != nil {
		opts.Runner = deps.Runner
	}
	if opts.Getenv == nil && deps.Getenv != nil {
		opts.Getenv = deps.Getenv
	}

	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}

	var biometricMode string
	explicitBiometric := strings.TrimSpace(*biometricFlag) != "" || strings.TrimSpace(getenv(bsq.EnvWebBiometric)) != ""
	if explicitBiometric {
		cfg := bsq.ResolveWebConfig("", bsq.WebConfig{Biometric: *biometricFlag}, getenv, nil)
		mode, err := bsq.ValidateWebBiometric(cfg.Biometric)
		if err != nil {
			fmt.Fprintf(stderr, "bsq web daemon: %v\n", err)
			return 1
		}
		biometricMode = mode
	}

	var err error
	switch action {
	case "print":
		err = PrintDaemonWithBiometric(opts, biometricMode)
	case "install":
		err = InstallDaemonWithBiometric(context.Background(), opts, biometricMode)
	case "uninstall":
		err = UninstallDaemon(context.Background(), opts)
	}
	if err != nil {
		fmt.Fprintf(stderr, "bsq web daemon: %v\n", err)
		return 1
	}
	return 0
}
