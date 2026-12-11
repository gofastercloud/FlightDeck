package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/repomap"
)

type repomapCmdDeps struct {
	getwd    func() (string, error)
	generate func(string, repomap.Options) (repomap.Result, error)
}

func defaultRepomapCmdDeps() repomapCmdDeps {
	return repomapCmdDeps{
		getwd:    os.Getwd,
		generate: repomap.Generate,
	}
}

func repomapUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage: bsq repomap [dir] [flags]

Flags:
  --budget N        Token budget (default 2000; <0 for unlimited)
  --lang LIST       Comma-separated languages (go,ts,js,py,md)
  --include-tests   Include *_test.go files
  --prefix          Wrap output in the immutable prompt-prefix header
  --json            Emit structured JSON output
  --out FILE        Write output to FILE instead of stdout`)
}

func runRepomapCmd(args []string, stdout, stderr io.Writer, deps *repomapCmdDeps) int {
	if deps == nil {
		d := defaultRepomapCmdDeps()
		deps = &d
	} else {
		def := defaultRepomapCmdDeps()
		if deps.getwd == nil {
			deps.getwd = def.getwd
		}
		if deps.generate == nil {
			deps.generate = def.generate
		}
	}

	fs := flag.NewFlagSet("repomap", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		budget       int
		langRaw      string
		includeTests bool
		prefix       bool
		jsonOut      bool
		outFile      string
	)
	fs.IntVar(&budget, "budget", repomap.DefaultBudgetTokens, "token budget")
	fs.StringVar(&langRaw, "lang", "", "comma-separated languages")
	fs.BoolVar(&includeTests, "include-tests", false, "include *_test.go files")
	fs.BoolVar(&prefix, "prefix", false, "emit immutable prompt-prefix block")
	fs.BoolVar(&jsonOut, "json", false, "emit JSON output")
	fs.StringVar(&outFile, "out", "", "write output to file")
	fs.Usage = func() { repomapUsage(stderr) }

	// Allow [dir] either before or after flags.
	flagArgs, posArgs := splitRepomapArgs(args)
	if err := fs.Parse(flagArgs); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	posArgs = append(posArgs, fs.Args()...)
	if len(posArgs) > 1 {
		fmt.Fprintf(stderr, "bsq repomap: unexpected extra arguments: %s\n", strings.Join(posArgs[1:], " "))
		return 2
	}

	dir := ""
	if len(posArgs) == 1 {
		dir = strings.TrimSpace(posArgs[0])
	}
	if dir == "" {
		wd, err := deps.getwd()
		if err != nil {
			fmt.Fprintf(stderr, "bsq repomap: %v\n", err)
			return 1
		}
		dir = wd
	}

	var langs []string
	if strings.TrimSpace(langRaw) != "" {
		for _, part := range strings.Split(langRaw, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				langs = append(langs, trimmed)
			}
		}
	}

	res, err := deps.generate(dir, repomap.Options{
		BudgetTokens: budget,
		Languages:    langs,
		IncludeTests: includeTests,
	})
	if err != nil {
		fmt.Fprintf(stderr, "bsq repomap: %v\n", err)
		return 1
	}

	var output string
	switch {
	case jsonOut:
		if prefix {
			res.Rendered = res.RenderPrefix()
			res.EstimatedTokens = repomap.EstimateTokens(res.Rendered)
		}
		raw, err := json.MarshalIndent(res, "", "  ")
		if err != nil {
			fmt.Fprintf(stderr, "bsq repomap: marshal json: %v\n", err)
			return 1
		}
		output = string(raw) + "\n"
	case prefix:
		output = res.RenderPrefix()
	default:
		output = res.Rendered
	}

	if strings.TrimSpace(outFile) != "" {
		cleanOut := filepath.Clean(outFile)
		if parent := filepath.Dir(cleanOut); parent != "." {
			if err := os.MkdirAll(parent, 0o755); err != nil {
				fmt.Fprintf(stderr, "bsq repomap: mkdir %s: %v\n", parent, err)
				return 1
			}
		}
		if err := os.WriteFile(cleanOut, []byte(output), 0o644); err != nil {
			fmt.Fprintf(stderr, "bsq repomap: write %s: %v\n", cleanOut, err)
			return 1
		}
		return 0
	}

	if _, err := io.WriteString(stdout, output); err != nil {
		fmt.Fprintf(stderr, "bsq repomap: write stdout: %v\n", err)
		return 1
	}
	return 0
}

func splitRepomapArgs(args []string) (flagArgs, posArgs []string) {
	valueFlags := map[string]bool{
		"-budget":  true,
		"--budget": true,
		"-lang":    true,
		"--lang":   true,
		"-out":     true,
		"--out":    true,
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			posArgs = append(posArgs, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") {
			flagArgs = append(flagArgs, a)
			if valueFlags[a] && !strings.Contains(a, "=") && i+1 < len(args) {
				i++
				flagArgs = append(flagArgs, args[i])
			}
			continue
		}
		posArgs = append(posArgs, a)
	}
	return flagArgs, posArgs
}
