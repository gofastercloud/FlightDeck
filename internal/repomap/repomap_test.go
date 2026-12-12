package repomap

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type stubEnricher struct {
	extra map[string][]Symbol
}

func (s stubEnricher) EnrichFile(relPath string, lang string) ([]Symbol, error) {
	return s.extra[relPath], nil
}

func writeTestFile(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", full, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", full, err)
	}
}

func TestGenerate_DeterminismAndPolyglot(t *testing.T) {
	dir := t.TempDir()

	// Skipped directories should never appear.
	writeTestFile(t, dir, ".git/config.go", "package git\nfunc Hidden() {}\n")
	writeTestFile(t, dir, "node_modules/pkg/index.js", "export function Ignored() {}\n")
	writeTestFile(t, dir, "vendor/lib/lib.go", "package lib\nfunc Vendored() {}\n")
	writeTestFile(t, dir, ".bsq/state.md", "# Hidden\n")
	writeTestFile(t, dir, "__pycache__/mod.py", "def ignored():\n    pass\n")

	// Go files (including a test file excluded by default).
	writeTestFile(t, dir, "pkg/alpha/alpha.go", `package alpha

const Version = "1.0.0"

var DefaultTimeout = 30

type Store interface {
	Get(key string) (string, error)
	Put(key, val string) error
}

type Config struct {
	Host string
	Port int
	secret string
}

func NewConfig(host string, port int) *Config {
	return &Config{Host: host, Port: port}
}

func (c *Config) Address() string {
	return c.Host
}

func unexportedHelper() {}
`)
	writeTestFile(t, dir, "pkg/alpha/alpha_test.go", `package alpha
func TestAlphaHelper() {}
`)

	// TypeScript, Python, and Markdown fallback files.
	writeTestFile(t, dir, "web/client.ts", `export interface ApiOptions {
  baseUrl: string;
}
export class ApiClient {
  constructor(opts: ApiOptions) {}
}
export type ClientID = string;
export async function fetchStatus(id: ClientID) {
  return id;
}
export const DEFAULT_TIMEOUT = 5000;
const privateVal = 1;
`)
	writeTestFile(t, dir, "scripts/sync.py", `class SyncRunner:
    pass

def run_sync(target: str) -> bool:
    return True

async def async_poll(interval: int) -> None:
    pass

def _internal_helper():
    pass
`)
	writeTestFile(t, dir, "README.md", `# BorderSquirrel
## Architecture
`+"```markdown\n# Ignored Heading Inside Code Block\n```\n"+`### Subheading Excluded
`)

	res1, err := Generate(dir, Options{})
	if err != nil {
		t.Fatalf("Generate 1: %v", err)
	}
	res2, err := Generate(dir, Options{})
	if err != nil {
		t.Fatalf("Generate 2: %v", err)
	}

	if res1.Rendered != res2.Rendered {
		t.Fatalf("non-deterministic rendered output:\n---1---\n%s\n---2---\n%s", res1.Rendered, res2.Rendered)
	}
	if res1.PrefixHash != res2.PrefixHash || res1.PrefixHash == "" {
		t.Fatalf("PrefixHash mismatch or empty: %q vs %q", res1.PrefixHash, res2.PrefixHash)
	}
	if strings.Contains(res1.Rendered, "\r\n") {
		t.Fatal("rendered output contains CRLF")
	}
	if strings.Contains(res1.Rendered, dir) {
		t.Fatalf("rendered output leaked host temp dir %q", dir)
	}

	// Verify skipped dirs and test exclusion.
	for _, forbidden := range []string{"Hidden", "Ignored", "Vendored", "TestAlphaHelper", "unexportedHelper", "_internal_helper", "privateVal", "Ignored Heading Inside Code Block", "Subheading Excluded"} {
		if strings.Contains(res1.Rendered, forbidden) {
			t.Fatalf("unexpected symbol %q in output:\n%s", forbidden, res1.Rendered)
		}
	}

	// Verify expected Go & polyglot symbols.
	for _, want := range []string{
		"## README.md",
		"# BorderSquirrel",
		"## Architecture",
		"## pkg/alpha/alpha.go [pkg: alpha]",
		"type Store interface { Get(key string) (string, error); Put(key, val string) error }",
		"type Config struct { Host string; Port int }",
		"func NewConfig(host string, port int) *Config",
		"func (c *Config) Address() string",
		"const Version",
		"var DefaultTimeout",
		"## scripts/sync.py",
		"class SyncRunner",
		"def run_sync(target: str) -> bool",
		"async def async_poll(interval: int) -> None",
		"## web/client.ts",
		"export interface ApiOptions",
		"export class ApiClient",
		"export type ClientID",
		"export function fetchStatus(id: ClientID)",
		"export const DEFAULT_TIMEOUT",
	} {
		if !strings.Contains(res1.Rendered, want) {
			t.Fatalf("missing %q in rendered output:\n%s", want, res1.Rendered)
		}
	}

	// IncludeTests: true should include alpha_test.go.
	resTests, err := Generate(dir, Options{IncludeTests: true})
	if err != nil {
		t.Fatalf("Generate IncludeTests: %v", err)
	}
	if !strings.Contains(resTests.Rendered, "TestAlphaHelper") {
		t.Fatalf("expected TestAlphaHelper when IncludeTests=true")
	}

	// Language filter: go only.
	resGo, err := Generate(dir, Options{Languages: []string{"go"}})
	if err != nil {
		t.Fatalf("Generate go filter: %v", err)
	}
	if strings.Contains(resGo.Rendered, "web/client.ts") || strings.Contains(resGo.Rendered, "README.md") {
		t.Fatalf("language filter did not exclude non-go files:\n%s", resGo.Rendered)
	}
}

func TestGenerate_TokenBudgetAndRenderPrefix(t *testing.T) {
	dir := t.TempDir()

	var sb strings.Builder
	sb.WriteString("package big\n\n")
	sb.WriteString("type CoreService interface {\n\tRun() error\n}\n\n")
	for i := 0; i < 40; i++ {
		name := string(rune('A'+i%26)) + string(rune('A'+i/26))
		sb.WriteString("func ExportedFunc" + name + "(arg string) error { return nil }\n")
	}
	writeTestFile(t, dir, "big/service.go", sb.String())

	// Unlimited budget (< 0) should not truncate.
	full, err := Generate(dir, Options{BudgetTokens: -1})
	if err != nil {
		t.Fatalf("Generate unlimited: %v", err)
	}
	if full.Truncated {
		t.Fatal("expected Truncated=false for unlimited budget")
	}

	// Tight budget must enforce EstimatedTokens <= BudgetTokens and emit notice.
	budget := 80
	bounded, err := Generate(dir, Options{BudgetTokens: budget})
	if err != nil {
		t.Fatalf("Generate bounded: %v", err)
	}
	if !bounded.Truncated {
		t.Fatal("expected Truncated=true for tight budget")
	}
	if bounded.EstimatedTokens > budget {
		t.Fatalf("EstimatedTokens=%d exceeded BudgetTokens=%d", bounded.EstimatedTokens, budget)
	}
	if !strings.Contains(bounded.Rendered, "... (truncated to fit 80 token budget)") {
		t.Fatalf("missing truncation notice:\n%s", bounded.Rendered)
	}
	// CoreService interface should outrank regular functions.
	if !strings.Contains(bounded.Rendered, "CoreService") {
		t.Fatalf("expected high-priority interface CoreService to be retained:\n%s", bounded.Rendered)
	}

	prefix := bounded.RenderPrefix()
	if !strings.HasPrefix(prefix, "# Repository Symbol Map (Immutable Prefix)\n") {
		t.Fatalf("unexpected RenderPrefix header:\n%s", prefix)
	}
	if !strings.Contains(prefix, "bsq lsp") {
		t.Fatalf("expected bsq lsp note in RenderPrefix:\n%s", prefix)
	}
	if !strings.Contains(prefix, bounded.PrefixHash) {
		t.Fatalf("expected PrefixHash in RenderPrefix:\n%s", prefix)
	}
}

func TestGenerate_SymbolEnricherHook(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, dir, "app.ts", "export const VERSION = '1';\n")

	res, err := Generate(dir, Options{
		Enricher: stubEnricher{
			extra: map[string][]Symbol{
				"app.ts": {
					{Kind: KindConst, Name: "VERSION", Signature: "export const VERSION: string"},
					{Kind: KindFunc, Name: "boot", Signature: "export function boot(): Promise<void>"},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("Generate with enricher: %v", err)
	}
	if !strings.Contains(res.Rendered, "export const VERSION: string") || !strings.Contains(res.Rendered, "export function boot(): Promise<void>") {
		t.Fatalf("expected enriched symbols in output:\n%s", res.Rendered)
	}
}

func TestApplyBudget_ExactCapDeterminismAndRefCounting(t *testing.T) {
	files := []FileMap{
		{
			Path:     "pkg/core/types.go",
			Language: "go",
			Package:  "core",
			Symbols: []Symbol{
				{Kind: KindStruct, Name: "ZetaUnused", Signature: "type ZetaUnused struct { ID string }"},
				{Kind: KindStruct, Name: "AlphaContext", Signature: "type AlphaContext struct { Name string }"},
			},
		},
		{
			Path:     "pkg/core/ops.go",
			Language: "go",
			Package:  "core",
			Symbols: []Symbol{
				{Kind: KindFunc, Name: "RunA", Signature: "func RunA(ctx *AlphaContext, extra *AlphaContext) error"},
				{Kind: KindFunc, Name: "RunB", Signature: "func RunB(ctx *AlphaContext) error"},
				{Kind: KindFunc, Name: "RunC", Signature: "func RunC(ctx *AlphaContext) error"},
				{Kind: KindFunc, Name: "RunD", Signature: "func RunD(ctx *AlphaContext) error"},
			},
		},
	}

	// Cross-ref counting must boost AlphaContext over ZetaUnused under a tight budget.
	sel, rendered, truncated := applyBudget(files, 35)
	if !truncated {
		t.Fatal("expected truncated=true for budget 35")
	}
	if EstimateTokens(rendered) > 35 {
		t.Fatalf("EstimateTokens(rendered)=%d exceeded budget 35", EstimateTokens(rendered))
	}
	if !strings.Contains(rendered, "AlphaContext") {
		t.Fatalf("expected referenced AlphaContext to be retained:\n%s", rendered)
	}
	if len(sel) == 0 {
		t.Fatal("expected at least one selected file")
	}

	// Sweep a range of budgets and verify exact cap + determinism.
	for _, budget := range []int{0, 1, 5, 12, 25, 40, 60, 100, 200} {
		sel1, out1, trunc1 := applyBudget(files, budget)
		sel2, out2, trunc2 := applyBudget(files, budget)
		if out1 != out2 || trunc1 != trunc2 || len(sel1) != len(sel2) {
			t.Fatalf("non-deterministic applyBudget for budget=%d", budget)
		}
		if got := EstimateTokens(out1); got > budget {
			t.Fatalf("budget=%d exceeded: EstimateTokens=%d\nout:\n%s", budget, got, out1)
		}
	}
}

func makeSyntheticFiles(numFiles, symsPerFile int) []FileMap {
	files := make([]FileMap, numFiles)
	for fi := 0; fi < numFiles; fi++ {
		syms := make([]Symbol, symsPerFile)
		for si := 0; si < symsPerFile; si++ {
			name := fmt.Sprintf("Symbol_%d_%d", fi, si)
			kind := KindFunc
			sig := fmt.Sprintf("func %s(ctx *Symbol_%d_0, opt string) error", name, fi)
			if si == 0 {
				kind = KindStruct
				sig = fmt.Sprintf("type %s struct { Value string }", name)
			}
			syms[si] = Symbol{
				Kind:      kind,
				Name:      name,
				Signature: sig,
				Line:      si + 1,
			}
		}
		files[fi] = FileMap{
			Path:     fmt.Sprintf("internal/mod%03d/file.go", fi),
			Language: "go",
			Package:  fmt.Sprintf("mod%03d", fi),
			Symbols:  syms,
		}
	}
	return files
}

func BenchmarkBudget(b *testing.B) {
	files := makeSyntheticFiles(100, 15) // 1,500 symbols
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, out, truncated := applyBudget(files, 1500)
		if !truncated || len(out) == 0 {
			b.Fatalf("unexpected result: truncated=%v len=%d", truncated, len(out))
		}
	}
}

func BenchmarkGenerate(b *testing.B) {
	dir := b.TempDir()
	for fi := 0; fi < 20; fi++ {
		var sb strings.Builder
		fmt.Fprintf(&sb, "package mod%02d\n\n", fi)
		fmt.Fprintf(&sb, "type Service%02d struct {\n\tName string\n}\n\n", fi)
		for si := 0; si < 20; si++ {
			fmt.Fprintf(&sb, "func ExportedFunc%02d_%02d(s *Service%02d) error { return nil }\n", fi, si, fi)
		}
		rel := fmt.Sprintf("pkg/mod%02d/service.go", fi)
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(sb.String()), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := Generate(dir, Options{BudgetTokens: 1500})
		if err != nil {
			b.Fatal(err)
		}
		if res.FileCount == 0 {
			b.Fatal("expected non-empty repomap")
		}
	}
}
