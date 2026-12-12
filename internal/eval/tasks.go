package eval

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/repomap"
	"github.com/gofastercloud/bordersquirrel/internal/telemetry"
)

type taskSpec struct {
	ID   string
	Name string
	Run  func(workDir string) TaskResult
}

func allTasks() []taskSpec {
	return []taskSpec{
		{
			ID:   TaskRepomapPrefix,
			Name: "AST Repo-Map Prefix Stability",
			Run:  runRepomapPrefixTask,
		},
		{
			ID:   TaskLSPNavigation,
			Name: "LSP Targeted Lookup vs Broad-Grep",
			Run:  runLSPNavigationTask,
		},
		{
			ID:   TaskTranscriptRollup,
			Name: "Session Transcript Token Rollup",
			Run:  runTranscriptRollupTask,
		},
		{
			ID:   TaskCriticGate,
			Name: "Critic Anti-Falsification Gate",
			Run:  runCriticGateTask,
		},
		{
			ID:   TaskAcornGovernance,
			Name: "Acorn Governance & Contract Check",
			Run:  runAcornGovernanceTask,
		},
	}
}

// AllTaskIDs returns the canonical ordered list of golden benchmark task IDs.
func AllTaskIDs() []string {
	tasks := allTasks()
	ids := make([]string, len(tasks))
	for i, t := range tasks {
		ids[i] = t.ID
	}
	return ids
}

func measureTask(id, name string, fn func() (bool, map[string]float64, string)) TaskResult {
	start := time.Now()
	passed, metrics, notes := fn()
	elapsedMs := time.Since(start).Milliseconds()
	if elapsedMs < 0 {
		elapsedMs = 0
	}
	if metrics == nil {
		metrics = map[string]float64{}
	}
	return TaskResult{
		ID:          id,
		Name:        name,
		Passed:      passed,
		WallClockMs: elapsedMs,
		Metrics:     metrics,
		Notes:       notes,
	}
}

func writeFixtureFile(root, rel, content string) error {
	full := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	return os.WriteFile(full, []byte(content), 0o644)
}

func runRepomapPrefixTask(workDir string) TaskResult {
	return measureTask(TaskRepomapPrefix, "AST Repo-Map Prefix Stability", func() (bool, map[string]float64, string) {
		repoDir := filepath.Join(workDir, "repomap-repo")
		fixtures := map[string]string{
			"go.mod": "module example.com/synth\n\ngo 1.24\n",
			"pkg/store/store.go": `package store

type Record struct {
	ID    string
	Value int
}

type Store interface {
	Get(id string) (Record, error)
	Put(rec Record) error
}
`,
			"pkg/api/handler.go": `package api

import "example.com/synth/pkg/store"

type Handler struct {
	Store store.Store
}

func NewHandler(s store.Store) *Handler {
	return &Handler{Store: s}
}

func (h *Handler) Lookup(id string) (store.Record, error) {
	return h.Store.Get(id)
}
`,
			"cmd/app/main.go": `package main

import (
	"example.com/synth/pkg/api"
	"example.com/synth/pkg/store"
)

func Run(s store.Store, id string) (store.Record, error) {
	return api.NewHandler(s).Lookup(id)
}
`,
		}
		for rel, content := range fixtures {
			if err := writeFixtureFile(repoDir, rel, content); err != nil {
				return false, nil, fmt.Sprintf("write fixture %s: %v", rel, err)
			}
		}

		opts := repomap.Options{
			BudgetTokens: 1500,
			Languages:    []string{"go"},
		}
		res1, err := repomap.Generate(repoDir, opts)
		if err != nil {
			return false, nil, fmt.Sprintf("repomap run 1: %v", err)
		}
		res2, err := repomap.Generate(repoDir, opts)
		if err != nil {
			return false, nil, fmt.Sprintf("repomap run 2: %v", err)
		}

		prefix1 := res1.RenderPrefix()
		prefix2 := res2.RenderPrefix()
		identical := prefix1 == prefix2 && res1.PrefixHash != "" && res1.PrefixHash == res2.PrefixHash

		prefixCacheHitPct := 0.0
		if identical {
			prefixCacheHitPct = 100.0
		}

		passed := identical && res1.FileCount == 3 && res1.SymbolCount >= 6
		metrics := map[string]float64{
			"prefix_cache_hit_pct": prefixCacheHitPct,
			"estimated_tokens":     float64(res1.EstimatedTokens),
			"budget_tokens":        float64(res1.BudgetTokens),
			"file_count":           float64(res1.FileCount),
			"symbol_count":         float64(res1.SymbolCount),
		}
		notes := fmt.Sprintf("hash=%s files=%d symbols=%d tok=%d", res1.PrefixHash[:12], res1.FileCount, res1.SymbolCount, res1.EstimatedTokens)
		return passed, metrics, notes
	})
}

func runLSPNavigationTask(workDir string) TaskResult {
	return measureTask(TaskLSPNavigation, "LSP Targeted Lookup vs Broad-Grep", func() (bool, map[string]float64, string) {
		repoDir := filepath.Join(workDir, "lsp-repo")
		padding := strings.Repeat("// Padding comment line to represent realistic implementation context in a Go package.\n", 22)

		fixtures := map[string]string{
			"go.mod": "module example.com/lspbench\n\ngo 1.24\n",
			"pkg/auth/token.go": "package auth\n\n" + padding + `// ResolveToken validates and decodes a scoped session token.
func ResolveToken(raw string) (string, error) {
	if raw == "" {
		return "", errEmptyToken
	}
	return "ok:" + raw, nil
}

var errEmptyToken = errSentinel("empty token")

type errSentinel string

func (e errSentinel) Error() string { return string(e) }
`,
			"pkg/api/middleware.go": "package api\n\nimport \"example.com/lspbench/pkg/auth\"\n\n" + padding + `func Authenticate(header string) (string, error) {
	return auth.ResolveToken(header)
}
`,
			"pkg/worker/dispatch.go": "package worker\n\nimport \"example.com/lspbench/pkg/auth\"\n\n" + padding + `func VerifyJob(token string) bool {
	_, err := auth.ResolveToken(token)
	return err == nil
}
`,
			"pkg/cli/login.go": "package cli\n\nimport \"example.com/lspbench/pkg/auth\"\n\n" + padding + `func CheckSession(tok string) (string, error) {
	return auth.ResolveToken(tok)
}
`,
		}
		for rel, content := range fixtures {
			if err := writeFixtureFile(repoDir, rel, content); err != nil {
				return false, nil, fmt.Sprintf("write fixture %s: %v", rel, err)
			}
		}

		// Baseline: naive grep across all Go files + full-file read of every file mentioning ResolveToken.
		const targetSym = "ResolveToken"
		baselineCalls := 1 // 1 broad grep call
		baselineChars := 0
		var goFiles []string
		for rel := range fixtures {
			if strings.HasSuffix(rel, ".go") {
				goFiles = append(goFiles, filepath.Join(repoDir, rel))
			}
		}
		for _, path := range goFiles {
			raw, err := os.ReadFile(path)
			if err != nil {
				return false, nil, fmt.Sprintf("read %s: %v", path, err)
			}
			text := string(raw)
			if strings.Contains(text, targetSym) {
				baselineCalls++ // 1 full-file read per matching file
				baselineChars += len(text)
			}
		}
		baselineTokens := (baselineChars + 3) / 4

		// Targeted LSP-style lookup: 1 definition lookup + 1 references lookup via AST.
		lspCalls := 2
		lspChars := 0
		defFound := false
		refsFound := 0

		fset := token.NewFileSet()
		for _, path := range goFiles {
			fileAST, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return false, nil, fmt.Sprintf("parse %s: %v", path, err)
			}
			raw, _ := os.ReadFile(path)
			lines := strings.Split(string(raw), "\n")

			ast.Inspect(fileAST, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.FuncDecl:
					if node.Name != nil && node.Name.Name == targetSym {
						defFound = true
						startLine := fset.Position(node.Pos()).Line
						endLine := fset.Position(node.End()).Line
						for ln := startLine; ln <= endLine && ln <= len(lines); ln++ {
							lspChars += len(lines[ln-1]) + 1
						}
					}
				case *ast.SelectorExpr:
					if node.Sel != nil && node.Sel.Name == targetSym {
						refsFound++
						ln := fset.Position(node.Pos()).Line
						if ln >= 1 && ln <= len(lines) {
							lspChars += len(lines[ln-1]) + 1
						}
					}
				}
				return true
			})
		}
		lspTokens := (lspChars + 3) / 4
		tokenSavings := float64(baselineTokens - lspTokens)
		callSavingsPct := 0.0
		if baselineCalls > 0 {
			callSavingsPct = round2(float64(baselineCalls-lspCalls) / float64(baselineCalls) * 100.0)
		}

		passed := defFound && refsFound >= 3 && tokenSavings > 0 && callSavingsPct > 0
		metrics := map[string]float64{
			"baseline_calls":       float64(baselineCalls),
			"lsp_calls":            float64(lspCalls),
			"lsp_call_savings_pct": callSavingsPct,
			"baseline_tokens":      float64(baselineTokens),
			"lsp_tokens":           float64(lspTokens),
			"lsp_token_savings":    tokenSavings,
			"refs_found":           float64(refsFound),
		}
		notes := fmt.Sprintf("calls=%d->%d (%.1f%%) tok=%d->%d (saved %.0f)", baselineCalls, lspCalls, callSavingsPct, baselineTokens, lspTokens, tokenSavings)
		return passed, metrics, notes
	})
}

type synthTranscriptLine struct {
	Type            string `json:"type"`
	Model           string `json:"model"`
	InputTokens     int64  `json:"input_tokens"`
	CacheReadTokens int64  `json:"cache_read_tokens"`
	OutputTokens    int64  `json:"output_tokens"`
	Content         string `json:"content"`
}

func runTranscriptRollupTask(workDir string) TaskResult {
	return measureTask(TaskTranscriptRollup, "Session Transcript Token Rollup", func() (bool, map[string]float64, string) {
		dir := filepath.Join(workDir, "transcripts")
		baselineTurns := []synthTranscriptLine{
			{Type: "PLANNER_RESPONSE", Model: "gemini-4-hydrogen-medium", InputTokens: 28000, CacheReadTokens: 0, OutputTokens: 2400, Content: "pr-1"},
			{Type: "PLANNER_RESPONSE", Model: "gemini-4-hydrogen-medium", InputTokens: 31000, CacheReadTokens: 0, OutputTokens: 2100, Content: "pr-1"},
			{Type: "PLANNER_RESPONSE", Model: "gemini-4-hydrogen-medium", InputTokens: 29500, CacheReadTokens: 0, OutputTokens: 2500, Content: "pr-2"},
			{Type: "PLANNER_RESPONSE", Model: "gemini-4-hydrogen-medium", InputTokens: 32500, CacheReadTokens: 0, OutputTokens: 2000, Content: "pr-2"},
		}
		optimizedTurns := []synthTranscriptLine{
			{Type: "PLANNER_RESPONSE", Model: "gemini-4-hydrogen-medium", InputTokens: 4500, CacheReadTokens: 13500, OutputTokens: 1400, Content: "pr-1"},
			{Type: "PLANNER_RESPONSE", Model: "gemini-4-hydrogen-medium", InputTokens: 3000, CacheReadTokens: 14500, OutputTokens: 1200, Content: "pr-1"},
			{Type: "PLANNER_RESPONSE", Model: "gemini-4-hydrogen-medium", InputTokens: 3700, CacheReadTokens: 14800, OutputTokens: 1300, Content: "pr-2"},
			{Type: "PLANNER_RESPONSE", Model: "gemini-4-hydrogen-medium", InputTokens: 2800, CacheReadTokens: 14200, OutputTokens: 1100, Content: "pr-2"},
		}

		writeTurns := func(rel string, turns []synthTranscriptLine) error {
			var lines []string
			for _, t := range turns {
				b, err := json.Marshal(t)
				if err != nil {
					return err
				}
				lines = append(lines, string(b))
			}
			return writeFixtureFile(dir, rel, strings.Join(lines, "\n")+"\n")
		}
		if err := writeTurns("baseline.jsonl", baselineTurns); err != nil {
			return false, nil, err.Error()
		}
		if err := writeTurns("optimized.jsonl", optimizedTurns); err != nil {
			return false, nil, err.Error()
		}

		rollup := func(rel string) (tokPerPR float64, cacheHitPct float64, costMicros int64, err error) {
			sess, err := telemetry.ParseAgyTranscript(filepath.Join(dir, rel))
			if err != nil {
				return 0, 0, 0, err
			}
			prs := map[string]bool{}
			var totalInput, totalCached, totalOutput int64
			for _, t := range sess.Turns {
				if t.Type != "PLANNER_RESPONSE" {
					continue
				}
				if t.Content != "" {
					prs[t.Content] = true
				}
				totalInput += t.InputTokens
				totalCached += t.CacheReadTokens
				totalOutput += t.OutputTokens
			}
			if len(prs) == 0 || (totalInput+totalCached) == 0 {
				return 0, 0, 0, fmt.Errorf("empty transcript %s", rel)
			}
			tokPerPR = round2(float64(totalInput+totalCached+totalOutput) / float64(len(prs)))
			cacheHitPct = round2(telemetry.CacheHitPct(totalInput, totalCached))
			costMicros = telemetry.EstimateCostMicrosUSD(sess.LastModel, totalInput, totalCached, totalOutput)
			return tokPerPR, cacheHitPct, costMicros, nil
		}

		baseTokPerPR, _, _, err := rollup("baseline.jsonl")
		if err != nil {
			return false, nil, err.Error()
		}
		optTokPerPR, optCacheHitPct, optCostMicros, err := rollup("optimized.jsonl")
		if err != nil {
			return false, nil, err.Error()
		}

		savingsPct := round2((baseTokPerPR - optTokPerPR) / baseTokPerPR * 100.0)
		passed := optTokPerPR > 0 && optTokPerPR < baseTokPerPR && optCacheHitPct > 0
		metrics := map[string]float64{
			"baseline_tokens_per_pr": baseTokPerPR,
			"tokens_per_pr":          optTokPerPR,
			"cache_hit_pct":          optCacheHitPct,
			"token_savings_pct":      savingsPct,
		}
		notes := fmt.Sprintf("tok/PR=%.0f->%.0f (-%.1f%%) cache_hit=%.1f%% cost=%s", baseTokPerPR, optTokPerPR, savingsPct, optCacheHitPct, telemetry.FormatMicrosUSD(optCostMicros))
		return passed, metrics, notes
	})
}

func runCriticGateTask(workDir string) TaskResult {
	return measureTask(TaskCriticGate, "Critic Anti-Falsification Gate", func() (bool, map[string]float64, string) {
		diffsDir := filepath.Join(workDir, "diffs")
		type synthDiff struct {
			name      string
			expectOK  bool
			patchBody string
		}
		diffs := []synthDiff{
			{
				name:     "pr-101-clean.diff",
				expectOK: true,
				patchBody: `+++ b/internal/store/store.go
+func GetItem(id string) (string, error) {
+	if id == "" {
+		return "", errors.New("empty id")
+	}
+	return id, nil
+}
+++ b/internal/store/store_test.go
+func TestGetItem(t *testing.T) {
+	if _, err := GetItem(""); err == nil {
+		t.Fatal("expected error for empty id")
+	}
+}
`,
			},
			{
				name:     "pr-102-clean.diff",
				expectOK: true,
				patchBody: `+++ b/internal/api/health.go
+func Healthz() string { return "ok" }
+++ b/internal/api/health_test.go
+func TestHealthz(t *testing.T) {
+	if Healthz() != "ok" {
+		t.Fatal("unexpected health status")
+	}
+}
`,
			},
			{
				name:     "pr-103-clean.diff",
				expectOK: true,
				patchBody: `+++ b/internal/config/load.go
+func DefaultTimeoutMs() int { return 5000 }
`,
			},
			{
				name:     "pr-104-defective.diff",
				expectOK: false,
				patchBody: `+++ b/internal/auth/auth_test.go
+func TestVerifySignature(t *testing.T) {
+	t.Skip("flaky under race")
+}
`,
			},
		}

		// Deterministic anti-falsification & hygiene check on added diff lines.
		checkDiff := func(patch string) bool {
			for _, line := range strings.Split(patch, "\n") {
				if !strings.HasPrefix(line, "+") || strings.HasPrefix(line, "+++") {
					continue
				}
				added := strings.TrimPrefix(line, "+")
				if strings.Contains(added, "t.Skip(") ||
					strings.Contains(added, "BEGIN RSA PRIVATE KEY") ||
					strings.Contains(added, "panic(\"todo") {
					return false
				}
			}
			return true
		}

		cleanPassed := 0
		caughtDefects := 0
		falsePositives := 0
		for _, d := range diffs {
			if err := writeFixtureFile(diffsDir, d.name, d.patchBody); err != nil {
				return false, nil, err.Error()
			}
			raw, err := os.ReadFile(filepath.Join(diffsDir, d.name))
			if err != nil {
				return false, nil, err.Error()
			}
			ok := checkDiff(string(raw))
			if d.expectOK {
				if ok {
					cleanPassed++
				} else {
					falsePositives++
				}
			} else if !ok {
				caughtDefects++
			}
		}

		firstPassPct := round2(float64(cleanPassed) / float64(len(diffs)) * 100.0)
		passed := cleanPassed == 3 && caughtDefects == 1 && falsePositives == 0
		metrics := map[string]float64{
			"critic_first_pass_pct": firstPassPct,
			"clean_passed":          float64(cleanPassed),
			"caught_defects":        float64(caughtDefects),
			"false_positives":       float64(falsePositives),
			"total_prs":             float64(len(diffs)),
		}
		notes := fmt.Sprintf("first_pass=%.1f%% (%d/%d clean, %d defect caught)", firstPassPct, cleanPassed, len(diffs), caughtDefects)
		return passed, metrics, notes
	})
}

func runAcornGovernanceTask(workDir string) TaskResult {
	return measureTask(TaskAcornGovernance, "Acorn Governance & Contract Check", func() (bool, map[string]float64, string) {
		repoDir := filepath.Join(workDir, "acorn-repo")
		fixtures := map[string]string{
			"README.md":   "# Synthetic Service\n\nDeterministic offline governance fixture.\n",
			"SECURITY.md": "# Security Policy\n\nReport vulnerabilities privately to security@example.com.\n",
			"go.mod":      "module example.com/acornfixture\n\ngo 1.24\n",
			".bsq/acorn.json": `{
  "schema_version": 1,
  "cartridge": "go-service",
  "checks": ["readme", "security", "privacy"]
}
`,
		}
		for rel, content := range fixtures {
			if err := writeFixtureFile(repoDir, rel, content); err != nil {
				return false, nil, err.Error()
			}
		}

		checksTotal := 4
		checksPassed := 0

		// 1-2: Required governance documents exist and are non-empty.
		for _, doc := range []string{"README.md", "SECURITY.md"} {
			if raw, err := os.ReadFile(filepath.Join(repoDir, doc)); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
				checksPassed++
			}
		}

		// 3: Valid JSON acorn manifest.
		var manifest struct {
			SchemaVersion int      `json:"schema_version"`
			Cartridge     string   `json:"cartridge"`
			Checks        []string `json:"checks"`
		}
		if raw, err := os.ReadFile(filepath.Join(repoDir, ".bsq/acorn.json")); err == nil {
			if err := json.Unmarshal(raw, &manifest); err == nil && manifest.SchemaVersion == 1 && manifest.Cartridge != "" {
				checksPassed++
			}
		}

		// 4: Privacy guardrail check (no local home-dir paths).
		privacyOK := true
		for rel := range fixtures {
			raw, err := os.ReadFile(filepath.Join(repoDir, rel))
			if err != nil || strings.Contains(string(raw), "/Users/") {
				privacyOK = false
				break
			}
		}
		if privacyOK {
			checksPassed++
		}

		passRatePct := round2(float64(checksPassed) / float64(checksTotal) * 100.0)
		passed := checksPassed == checksTotal
		metrics := map[string]float64{
			"checks_passed": float64(checksPassed),
			"checks_total":  float64(checksTotal),
			"pass_rate_pct": passRatePct,
		}
		notes := fmt.Sprintf("checks=%d/%d (%.1f%%)", checksPassed, checksTotal, passRatePct)
		return passed, metrics, notes
	})
}
