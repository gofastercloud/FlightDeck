package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/lsp"
)

type lspCmdDeps struct {
	getwd    func() (string, error)
	lookPath func(string) (string, error)
	queryDef func(context.Context, lsp.Target, lsp.QueryOptions) (lsp.NavResult, error)
	queryRef func(context.Context, lsp.Target, lsp.QueryOptions) (lsp.NavResult, error)
	queryHov func(context.Context, lsp.Target, lsp.QueryOptions) (lsp.HoverResult, error)
	querySym func(context.Context, string, lsp.QueryOptions) (lsp.SymbolResult, error)
	detect   func(string) []lsp.ServerStatus
	stop     func(context.Context, string, string, bool) (lsp.StopResult, error)
}

func defaultLSPCmdDeps() lspCmdDeps {
	return lspCmdDeps{
		getwd:    os.Getwd,
		queryDef: lsp.QueryDefinition,
		queryRef: lsp.QueryReferences,
		queryHov: lsp.QueryHover,
		querySym: lsp.QuerySymbols,
		detect:   lsp.DetectAll,
		stop:     lsp.StopDaemons,
	}
}

func lspUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage: bsq lsp <subcommand> [flags] <target|query>

Subcommands:
  def <file>:<line>:<col>    Go to definition (1-based line and column)
  refs <file>:<line>:<col>   Find references (1-based line and column)
  hover <file>:<line>:<col>  Show type/doc hover info at position
  syms <query>               Search workspace symbols
  status                     Show detected language servers and daemon state
  stop                       Stop running warm LSP daemon(s)

Flags:
  --json                     Emit compact JSON output
  --root, --worktree DIR     Worktree root directory (default: current directory)
  --all                      Stop all running LSP daemons (with stop)
  --no-daemon                Use one-shot stdio LSP client instead of warm socket daemon
  --include-decl             Include declaration in refs results (default: true)
  --timeout DURATION         Request timeout (default: 15s)

Exit Codes:
  0  Success (including graceful fallback when no language server is installed)
  1  Operational / LSP protocol error
  2  Invalid arguments or malformed <file>:<line>:<col> target`)
}

func runLSPCmd(args []string, stdout, stderr io.Writer, deps *lspCmdDeps) int {
	if deps == nil {
		d := defaultLSPCmdDeps()
		deps = &d
	} else {
		def := defaultLSPCmdDeps()
		if deps.getwd == nil {
			deps.getwd = def.getwd
		}
		if deps.queryDef == nil {
			deps.queryDef = def.queryDef
		}
		if deps.queryRef == nil {
			deps.queryRef = def.queryRef
		}
		if deps.queryHov == nil {
			deps.queryHov = def.queryHov
		}
		if deps.querySym == nil {
			deps.querySym = def.querySym
		}
		if deps.detect == nil {
			deps.detect = def.detect
		}
		if deps.stop == nil {
			deps.stop = def.stop
		}
	}

	if len(args) == 0 {
		lspUsage(stderr)
		return lsp.ExitInvalid
	}
	sub := args[0]
	if sub == "-h" || sub == "--help" || sub == "help" {
		lspUsage(stdout)
		return lsp.ExitOK
	}
	rest := args[1:]

	if sub == "_daemon" {
		return runLSPDaemonSubcmd(rest, stderr)
	}

	fs := flag.NewFlagSet("bsq lsp "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	jsonOut := fs.Bool("json", false, "emit compact JSON")
	rootFlag := fs.String("root", "", "worktree root")
	worktreeFlag := fs.String("worktree", "", "worktree root")
	noDaemon := fs.Bool("no-daemon", false, "disable warm per-worktree daemon")
	includeDecl := fs.Bool("include-decl", true, "include declaration in refs")
	allFlag := fs.Bool("all", false, "stop all running LSP daemons")
	timeout := fs.Duration("timeout", 15*time.Second, "LSP request timeout")

	reordered := reorderFlagsFirst(rest, map[string]bool{
		"json":         false,
		"no-daemon":    false,
		"include-decl": false,
		"all":          false,
		"root":         true,
		"worktree":     true,
		"timeout":      true,
	})
	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return lsp.ExitOK
		}
		return lsp.ExitInvalid
	}

	root := strings.TrimSpace(*rootFlag)
	if root == "" {
		root = strings.TrimSpace(*worktreeFlag)
	}
	if root == "" && !(sub == "stop" && *allFlag) {
		wd, err := deps.getwd()
		if err != nil {
			if *jsonOut {
				return writeLSPErrorJSON(stdout, stderr, sub, false, "", err)
			}
			fmt.Fprintf(stderr, "bsq lsp: getwd: %v\n", err)
			return lsp.ExitError
		}
		root = wd
	}
	if root != "" {
		if abs, err := filepath.Abs(root); err == nil {
			root = abs
		}
	}

	opts := lsp.QueryOptions{
		Root:        root,
		NoDaemon:    *noDaemon,
		IncludeDecl: *includeDecl,
		Timeout:     *timeout,
		LookPath:    deps.lookPath,
	}

	ctx := context.Background()
	posArgs := fs.Args()

	switch sub {
	case "status":
		servers := deps.detect(root)
		res := lsp.StatusResult{Root: root, Servers: servers}
		if *jsonOut {
			return writeLSPJSON(stdout, stderr, res)
		}
		for _, s := range servers {
			state := "missing"
			if s.Installed {
				state = "installed"
				if s.DaemonRunning {
					state = "daemon-running"
				}
			}
			fmt.Fprintf(stdout, "%-26s %-10s %s\n", s.Name, state, strings.Join(s.Languages, ","))
		}
		return lsp.ExitOK

	case "def", "refs", "hover":
		if len(posArgs) != 1 {
			fmt.Fprintf(stderr, "bsq lsp %s: expected <file>:<line>:<col>\n", sub)
			return lsp.ExitInvalid
		}
		target, err := lsp.ParseTarget(posArgs[0])
		if err != nil {
			fmt.Fprintf(stderr, "bsq lsp %s: %v\n", sub, err)
			return lsp.ExitInvalid
		}
		if sub == "hover" {
			res, err := deps.queryHov(ctx, target, opts)
			if err != nil {
				if *jsonOut {
					return writeLSPErrorJSON(stdout, stderr, "hover", res.Available, res.Server, err)
				}
				fmt.Fprintf(stderr, "bsq lsp hover: %v\n", err)
				return lsp.ExitError
			}
			if *jsonOut {
				return writeLSPJSON(stdout, stderr, res)
			}
			if !res.Available {
				fmt.Fprintln(stdout, res.Message)
				return lsp.ExitOK
			}
			if strings.TrimSpace(res.Contents) == "" {
				fmt.Fprintln(stdout, "no hover information")
				return lsp.ExitOK
			}
			fmt.Fprintln(stdout, res.Contents)
			return lsp.ExitOK
		}

		var res lsp.NavResult
		if sub == "def" {
			res, err = deps.queryDef(ctx, target, opts)
		} else {
			res, err = deps.queryRef(ctx, target, opts)
		}
		if err != nil {
			if *jsonOut {
				return writeLSPErrorJSON(stdout, stderr, sub, res.Available, res.Server, err)
			}
			fmt.Fprintf(stderr, "bsq lsp %s: %v\n", sub, err)
			return lsp.ExitError
		}
		if *jsonOut {
			return writeLSPJSON(stdout, stderr, res)
		}
		if !res.Available {
			fmt.Fprintln(stdout, res.Message)
			return lsp.ExitOK
		}
		if len(res.Locations) == 0 {
			fmt.Fprintf(stdout, "no %s found\n", sub)
			return lsp.ExitOK
		}
		for _, loc := range res.Locations {
			fmt.Fprintln(stdout, loc.String())
		}
		return lsp.ExitOK

	case "syms":
		if len(posArgs) != 1 || strings.TrimSpace(posArgs[0]) == "" {
			fmt.Fprintln(stderr, "bsq lsp syms: expected <query>")
			return lsp.ExitInvalid
		}
		res, err := deps.querySym(ctx, posArgs[0], opts)
		if err != nil {
			if *jsonOut {
				return writeLSPErrorJSON(stdout, stderr, "syms", res.Available, res.Server, err)
			}
			fmt.Fprintf(stderr, "bsq lsp syms: %v\n", err)
			return lsp.ExitError
		}
		if *jsonOut {
			return writeLSPJSON(stdout, stderr, res)
		}
		if !res.Available {
			fmt.Fprintln(stdout, res.Message)
			return lsp.ExitOK
		}
		if len(res.Symbols) == 0 {
			fmt.Fprintln(stdout, "no symbols found")
			return lsp.ExitOK
		}
		for _, sym := range res.Symbols {
			if sym.Container != "" {
				fmt.Fprintf(stdout, "%s %s (%s)  %s:%d:%d\n", sym.Kind, sym.Name, sym.Container, sym.File, sym.Line, sym.Col)
			} else {
				fmt.Fprintf(stdout, "%s %s  %s:%d:%d\n", sym.Kind, sym.Name, sym.File, sym.Line, sym.Col)
			}
		}
		return lsp.ExitOK

	case "stop":
		if len(posArgs) != 0 {
			fmt.Fprintln(stderr, "bsq lsp stop: unexpected positional arguments")
			return lsp.ExitInvalid
		}
		res, err := deps.stop(ctx, "", root, *allFlag)
		if err != nil {
			if *jsonOut {
				return writeLSPErrorJSON(stdout, stderr, "stop", false, "", err)
			}
			fmt.Fprintf(stderr, "bsq lsp stop: %v\n", err)
			return lsp.ExitError
		}
		if *jsonOut {
			return writeLSPJSON(stdout, stderr, res)
		}
		if len(res.Stopped) == 0 {
			fmt.Fprintln(stdout, "no running lsp daemons")
			return lsp.ExitOK
		}
		for _, s := range res.Stopped {
			fmt.Fprintf(stdout, "stopped %s\n", s)
		}
		return lsp.ExitOK

	default:
		fmt.Fprintf(stderr, "bsq lsp: unknown subcommand %q\n", sub)
		lspUsage(stderr)
		return lsp.ExitInvalid
	}
}

func runLSPDaemonSubcmd(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("bsq lsp _daemon", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", "", "worktree root")
	serverName := fs.String("server", "", "server name")
	socketPath := fs.String("socket", "", "unix socket path")
	idle := fs.Duration("idle", lsp.DefaultDaemonIdleTimeout, "idle timeout")
	if err := fs.Parse(args); err != nil {
		return lsp.ExitInvalid
	}
	if *root == "" || *serverName == "" || *socketPath == "" {
		fmt.Fprintln(stderr, "bsq lsp _daemon: --root, --server, and --socket are required")
		return lsp.ExitInvalid
	}
	var spec lsp.ServerSpec
	found := false
	for _, s := range lsp.DefaultRegistry() {
		if s.Name == *serverName {
			spec = s
			found = true
			break
		}
	}
	if !found {
		fmt.Fprintf(stderr, "bsq lsp _daemon: unknown server %q\n", *serverName)
		return lsp.ExitInvalid
	}
	if err := lsp.ServeDaemon(context.Background(), *root, spec, *socketPath, *idle); err != nil {
		fmt.Fprintf(stderr, "bsq lsp _daemon: %v\n", err)
		return lsp.ExitError
	}
	return lsp.ExitOK
}

type lspErrorJSON struct {
	Command   string `json:"command"`
	Available bool   `json:"available"`
	Server    string `json:"server,omitempty"`
	Error     string `json:"error"`
}

func writeLSPErrorJSON(stdout, stderr io.Writer, cmd string, available bool, server string, err error) int {
	_ = writeLSPJSON(stdout, stderr, lspErrorJSON{
		Command:   cmd,
		Available: available,
		Server:    server,
		Error:     err.Error(),
	})
	return lsp.ExitError
}

func writeLSPJSON(stdout, stderr io.Writer, v any) int {
	b, err := json.Marshal(v)
	if err != nil {
		fmt.Fprintf(stderr, "bsq lsp: marshal json: %v\n", err)
		return lsp.ExitError
	}
	_, _ = fmt.Fprintln(stdout, string(b))
	return lsp.ExitOK
}

// reorderFlagsFirst moves known flags before positional arguments so callers can
// pass `bsq lsp def file:1:1 --json` as well as `bsq lsp def --json file:1:1`.
func reorderFlagsFirst(args []string, takesValue map[string]bool) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i:]...)
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			name := strings.TrimLeft(a, "-")
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				flags = append(flags, a)
				continue
			}
			flags = append(flags, a)
			if takesValue[name] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}
