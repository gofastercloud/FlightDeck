package cli

import (
	"context"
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

func resolveLSPDeps(deps *lspCmdDeps) *lspCmdDeps {
	def := lspCmdDeps{
		getwd: os.Getwd, queryDef: lsp.QueryDefinition, queryRef: lsp.QueryReferences,
		queryHov: lsp.QueryHover, querySym: lsp.QuerySymbols, detect: lsp.DetectAll, stop: lsp.StopDaemons,
	}
	if deps == nil {
		return &def
	}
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
	return deps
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
	deps = resolveLSPDeps(deps)
	if len(args) == 0 {
		lspUsage(stderr)
		return lsp.ExitInvalid
	}
	sub, rest := args[0], args[1:]
	if sub == "-h" || sub == "--help" || sub == "help" {
		lspUsage(stdout)
		return lsp.ExitOK
	}
	if sub == "_daemon" {
		return runLSPDaemonSubcmd(rest, stderr)
	}

	fs := newFlagSet("bsq lsp "+sub, stderr)
	jsonOut := fs.Bool("json", false, "emit compact JSON")
	rootFlag := fs.String("root", "", "worktree root")
	worktreeFlag := fs.String("worktree", "", "worktree root")
	noDaemon := fs.Bool("no-daemon", false, "disable warm per-worktree daemon")
	includeDecl := fs.Bool("include-decl", true, "include declaration in refs")
	allFlag := fs.Bool("all", false, "stop all running LSP daemons")
	timeout := fs.Duration("timeout", 15*time.Second, "LSP request timeout")

	posArgs, err := parseFlagsMixed(fs, rest)
	if err != nil {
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

	opts := lsp.QueryOptions{Root: root, NoDaemon: *noDaemon, IncludeDecl: *includeDecl, Timeout: *timeout, LookPath: deps.lookPath}
	ctx := context.Background()

	switch sub {
	case "status":
		servers := deps.detect(root)
		res := lsp.StatusResult{Root: root, Servers: servers}
		if *jsonOut {
			return writeCompactJSON(stdout, stderr, "bsq lsp", res)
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
			return emitLSPQueryResult(stdout, stderr, sub, *jsonOut, res.Available, res.Server, res.Message, res, err, func() {
				if strings.TrimSpace(res.Contents) == "" {
					fmt.Fprintln(stdout, "no hover information")
				} else {
					fmt.Fprintln(stdout, res.Contents)
				}
			})
		}
		var res lsp.NavResult
		if sub == "def" {
			res, err = deps.queryDef(ctx, target, opts)
		} else {
			res, err = deps.queryRef(ctx, target, opts)
		}
		return emitLSPQueryResult(stdout, stderr, sub, *jsonOut, res.Available, res.Server, res.Message, res, err, func() {
			if len(res.Locations) == 0 {
				fmt.Fprintf(stdout, "no %s found\n", sub)
				return
			}
			for _, loc := range res.Locations {
				fmt.Fprintln(stdout, loc.String())
			}
		})

	case "syms":
		if len(posArgs) != 1 || strings.TrimSpace(posArgs[0]) == "" {
			fmt.Fprintln(stderr, "bsq lsp syms: expected <query>")
			return lsp.ExitInvalid
		}
		res, err := deps.querySym(ctx, posArgs[0], opts)
		return emitLSPQueryResult(stdout, stderr, "syms", *jsonOut, res.Available, res.Server, res.Message, res, err, func() {
			if len(res.Symbols) == 0 {
				fmt.Fprintln(stdout, "no symbols found")
				return
			}
			for _, sym := range res.Symbols {
				if sym.Container != "" {
					fmt.Fprintf(stdout, "%s %s (%s)  %s:%d:%d\n", sym.Kind, sym.Name, sym.Container, sym.File, sym.Line, sym.Col)
				} else {
					fmt.Fprintf(stdout, "%s %s  %s:%d:%d\n", sym.Kind, sym.Name, sym.File, sym.Line, sym.Col)
				}
			}
		})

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
			return writeCompactJSON(stdout, stderr, "bsq lsp", res)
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

func emitLSPQueryResult(stdout, stderr io.Writer, sub string, jsonOut, available bool, server, msg string, res any, err error, render func()) int {
	if err != nil {
		if jsonOut {
			return writeLSPErrorJSON(stdout, stderr, sub, available, server, err)
		}
		fmt.Fprintf(stderr, "bsq lsp %s: %v\n", sub, err)
		return lsp.ExitError
	}
	if jsonOut {
		return writeCompactJSON(stdout, stderr, "bsq lsp", res)
	}
	if !available {
		fmt.Fprintln(stdout, msg)
		return lsp.ExitOK
	}
	render()
	return lsp.ExitOK
}

func runLSPDaemonSubcmd(args []string, stderr io.Writer) int {
	fs := newFlagSet("bsq lsp _daemon", stderr)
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
	for _, s := range lsp.DefaultRegistry() {
		if s.Name == *serverName {
			if err := lsp.ServeDaemon(context.Background(), *root, s, *socketPath, *idle); err != nil {
				fmt.Fprintf(stderr, "bsq lsp _daemon: %v\n", err)
				return lsp.ExitError
			}
			return lsp.ExitOK
		}
	}
	fmt.Fprintf(stderr, "bsq lsp _daemon: unknown server %q\n", *serverName)
	return lsp.ExitInvalid
}

type lspErrorJSON struct {
	Command   string `json:"command"`
	Available bool   `json:"available"`
	Server    string `json:"server,omitempty"`
	Error     string `json:"error"`
}

func writeLSPErrorJSON(stdout, stderr io.Writer, cmd string, available bool, server string, err error) int {
	_ = writeCompactJSON(stdout, stderr, "bsq lsp", lspErrorJSON{
		Command: cmd, Available: available, Server: server, Error: err.Error(),
	})
	return lsp.ExitError
}
