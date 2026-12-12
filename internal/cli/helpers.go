package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

func defaultStdio(stdout, stderr io.Writer) (io.Writer, io.Writer) {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	return stdout, stderr
}

func errExit(stderr io.Writer, prefix string, err error) int {
	if stderr == nil {
		stderr = os.Stderr
	}
	fmt.Fprintf(stderr, "%s: %v\n", prefix, err)
	return 1
}

// newFlagSet creates a FlagSet configured with flag.ContinueOnError and stderr output.
func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	if stderr != nil {
		fs.SetOutput(stderr)
	}
	return fs
}

// flagExitCode maps a flag.Parse error to a CLI exit code (0 on help, 2 otherwise).
func flagExitCode(err error) int {
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	return 2
}

// parseFlags parses args into fs, returning (0, false) on -h/--help, (2, false) on parse error, and (0, true) on success.
func parseFlags(fs *flag.FlagSet, args []string) (int, bool) {
	if err := fs.Parse(args); err != nil {
		return flagExitCode(err), false
	}
	return 0, true
}

// parseFlagsMixed parses flags even when positional arguments appear before flags.
func parseFlagsMixed(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	remaining := args
	for len(remaining) > 0 {
		if remaining[0] == "--" {
			positional = append(positional, remaining[1:]...)
			break
		}
		if err := fs.Parse(remaining); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			break
		}
		consumed := len(remaining) - fs.NArg()
		if consumed > 0 && remaining[consumed-1] == "--" {
			positional = append(positional, fs.Args()...)
			break
		}
		positional = append(positional, fs.Arg(0))
		remaining = fs.Args()[1:]
	}
	return positional, nil
}

// writeJSON encodes v as indented JSON to stdout, returning 1 on error.
func writeJSON(stdout, stderr io.Writer, label string, v any) int {
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		if stderr != nil {
			fmt.Fprintf(stderr, "%s: encode json: %v\n", label, err)
		}
		return 1
	}
	return 0
}

// writeCompactJSON encodes v as single-line JSON to stdout, returning 1 on error.
func writeCompactJSON(stdout, stderr io.Writer, label string, v any) int {
	b, err := json.Marshal(v)
	if err != nil {
		if stderr != nil {
			fmt.Fprintf(stderr, "%s: marshal json: %v\n", label, err)
		}
		return 1
	}
	_, _ = fmt.Fprintln(stdout, string(b))
	return 0
}

// writeJSONError writes a structured {"error": msg} JSON object to w and returns 1.
func writeJSONError(w io.Writer, msg string) int {
	if w == nil {
		w = os.Stderr
	}
	b, err := json.Marshal(struct {
		Error string `json:"error"`
	}{Error: msg})
	if err != nil {
		fmt.Fprintf(w, "{\"error\":%q}\n", msg)
		return 1
	}
	_, _ = fmt.Fprintln(w, string(b))
	return 1
}

// isJSONArgs reports whether args requests machine-readable JSON/JSONL output.
func isJSONArgs(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := strings.TrimSpace(args[i])
		if a == "--" {
			return false
		}
		switch strings.ToLower(a) {
		case "--json", "-json", "--jsonl", "-jsonl", "--format=json", "-format=json":
			return true
		case "--format", "-format":
			if i+1 < len(args) && strings.EqualFold(strings.TrimSpace(args[i+1]), "json") {
				return true
			}
		}
	}
	return false
}

// isTerminalWriter reports whether w is backed by a character device (TTY).
// Overridden in tests to verify TTY vs non-TTY deprecation behaviour.
var isTerminalWriter = func(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok || f == nil {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return (info.Mode() & os.ModeCharDevice) != 0
}

// emitDeprecation writes a deprecation warning to stderr unless suppressed via
// BSQ_NO_DEPRECATION_WARNINGS=1 or JSON output flags in args.
func emitDeprecation(stderr io.Writer, oldCmd, newCmd string, args []string) {
	if os.Getenv("BSQ_NO_DEPRECATION_WARNINGS") == "1" || isJSONArgs(args) {
		return
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	fmt.Fprintf(stderr, "bsq: \"bsq %s\" is deprecated and will be removed in v2.0.0; use \"bsq %s\" instead\n", oldCmd, newCmd)
}

func splitCSVList(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
