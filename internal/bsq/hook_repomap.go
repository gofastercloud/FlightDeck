package bsq

import (
	"strconv"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/repomap"
)

const (
	// EnvRepomapPrefix controls whether SessionStart and SubagentStart hooks inject
	// the immutable repository symbol map prefix (set to "0", "false", "off", or "no" to opt out).
	EnvRepomapPrefix = "BSQ_REPOMAP_PREFIX"

	// EnvRepomapBudget overrides the token budget for the auto-injected repo map prefix.
	EnvRepomapBudget = "BSQ_REPOMAP_BUDGET"

	defaultSessionRepomapBudget = 1500
)

const lspFirstNavigationGuidance = "Navigation (bsq lsp-first): Locate files/symbols in the repo map above, then use `bsq lsp def <file>:<line>:<col>`, `bsq lsp refs <file>:<line>:<col>`, `bsq lsp hover <file>:<line>:<col>`, and `bsq lsp syms <query>` instead of broad grep loops or full-file reads."

func repomapPrefixEnabled(env func(string) string) bool {
	raw := strings.ToLower(strings.TrimSpace(LookupEnv(env, EnvRepomapPrefix)))
	switch raw {
	case "0", "false", "off", "no":
		return false
	default:
		return true
	}
}

func resolveSessionRepomapBudget(env func(string) string) int {
	raw := LookupEnv(env, EnvRepomapBudget)
	if raw == "" {
		return defaultSessionRepomapBudget
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return defaultSessionRepomapBudget
	}
	return n
}

func buildSessionStartRepomapPrefix(workdir string, env func(string) string) string {
	if !repomapPrefixEnabled(env) {
		return ""
	}
	workdir = strings.TrimSpace(workdir)
	if workdir == "" {
		return ""
	}
	res, err := repomap.Generate(workdir, repomap.Options{
		BudgetTokens: resolveSessionRepomapBudget(env),
	})
	if err != nil || res.FileCount == 0 || strings.TrimSpace(res.Rendered) == "" {
		return ""
	}
	prefix := strings.TrimRight(repomap.RenderPrefix(res), "\n")
	if prefix == "" {
		return ""
	}
	return prefix + "\n" + lspFirstNavigationGuidance
}
