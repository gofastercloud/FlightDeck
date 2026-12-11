package skills

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestEmbeddedCatalog_All17PacksValidAndOSSOnly(t *testing.T) {
	packs := List()
	if len(packs) != 17 {
		t.Fatalf("expected 17 embedded skill packs, got %d", len(packs))
	}

	expected := map[string]Category{
		"acorn-builder":       CategoryMeta,
		"astro":               CategoryFramework,
		"axum":                CategoryFramework,
		"create-acorn":        CategoryMeta,
		"fastapi":             CategoryFramework,
		"go":                  CategoryLanguage,
		"hono-express":        CategoryFramework,
		"java":                CategoryLanguage,
		"javascript":          CategoryLanguage,
		"python":              CategoryLanguage,
		"react-nextjs":        CategoryFramework,
		"rust":                CategoryLanguage,
		"spring-boot":         CategoryFramework,
		"svelte-sveltekit":    CategoryFramework,
		"tailwind-modern-css": CategoryFramework,
		"typescript":          CategoryLanguage,
		"vue-nuxt":            CategoryFramework,
	}

	forbiddenCloudTerms := []string{
		"bordersquirrel-cloud",
		"hosted microvm",
		"teams cloud",
		"enterprise cloud",
		"paid tier",
	}

	seen := make(map[string]bool, len(packs))
	for _, p := range packs {
		seen[p.Name] = true
		wantCat, ok := expected[p.Name]
		if !ok {
			t.Fatalf("unexpected pack %q in catalog", p.Name)
		}
		if p.Category != wantCat {
			t.Fatalf("pack %q category = %q, want %q", p.Name, p.Category, wantCat)
		}
		if !utf8.ValidString(p.Content) {
			t.Fatalf("pack %q content is not valid UTF-8", p.Name)
		}
		if len(p.Content) == 0 || len(p.Content) > 16*1024 {
			t.Fatalf("pack %q size = %d bytes, want (0, 16384]", p.Name, len(p.Content))
		}
		lines := strings.Count(p.Content, "\n") + 1
		if lines > 80 {
			t.Fatalf("pack %q has %d lines, want <= 80", p.Name, lines)
		}
		lower := strings.ToLower(p.Content)
		if !strings.Contains(lower, "strictly additive") {
			t.Fatalf("pack %q must note strictly additive monotonic precedence", p.Name)
		}
		for _, term := range forbiddenCloudTerms {
			if strings.Contains(lower, term) {
				t.Fatalf("pack %q contains forbidden cloud term %q", p.Name, term)
			}
		}

		got, found := Get(p.Name)
		if !found || got.Name != p.Name || got.Content != p.Content {
			t.Fatalf("Get(%q) mismatch: found=%v", p.Name, found)
		}
	}

	for name := range expected {
		if !seen[name] {
			t.Fatalf("missing expected pack %q", name)
		}
	}
	if _, ok := Get("nonexistent-pack"); ok {
		t.Fatal("expected Get(nonexistent-pack) to return false")
	}
}

func TestDetect_DeterministicAcrossLanguagesAndFrameworks(t *testing.T) {
	if got := Detect(t.TempDir()); len(got) != 0 {
		t.Fatalf("expected empty detect on empty dir, got %v", got)
	}

	cases := []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{
			name: "go and python fastapi",
			files: map[string]string{
				"go.mod":           "module example.com/app\n",
				"requirements.txt": "fastapi==0.115.0\nuvicorn\n",
			},
			want: []string{"fastapi", "go", "python"},
		},
		{
			name: "typescript nextjs tailwind",
			files: map[string]string{
				"package.json":  `{"dependencies":{"next":"15.0.0","react":"19.0.0"},"devDependencies":{"typescript":"5.7.0","tailwindcss":"4.0.0"}}`,
				"tsconfig.json": `{}`,
			},
			want: []string{"react-nextjs", "tailwind-modern-css", "typescript"},
		},
		{
			name: "javascript hono-express",
			files: map[string]string{
				"package.json": `{"dependencies":{"hono":"4.0.0"}}`,
			},
			want: []string{"hono-express", "javascript"},
		},
		{
			name: "vue nuxt and sveltekit and astro via config globs",
			files: map[string]string{
				"package.json":     `{"dependencies":{}}`,
				"nuxt.config.ts":   "export default {}\n",
				"svelte.config.js": "export default {}\n",
				"astro.config.mjs": "export default {}\n",
			},
			want: []string{"astro", "javascript", "svelte-sveltekit", "vue-nuxt"},
		},
		{
			name: "rust axum",
			files: map[string]string{
				"Cargo.toml": "[package]\nname = \"svc\"\n[dependencies]\naxum = \"0.7\"\n",
			},
			want: []string{"axum", "rust"},
		},
		{
			name: "java spring boot gradle kts",
			files: map[string]string{
				"build.gradle.kts": "plugins { id(\"org.springframework.boot\") version \"3.3.0\" }\n",
			},
			want: []string{"java", "spring-boot"},
		},
		{
			name: "acorn cartridge repo",
			files: map[string]string{
				"acorn.json": `{"name":"my-acorn"}`,
			},
			want: []string{"acorn-builder"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for rel, content := range tc.files {
				full := filepath.Join(dir, rel)
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			got := Detect(dir)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Detect() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSync_IdempotentAndPathTraversalSafe(t *testing.T) {
	workdir := t.TempDir()
	cacheRoot := t.TempDir()

	agentsMD := filepath.Join(workdir, "AGENTS.md")
	if err := os.WriteFile(agentsMD, []byte("# Repo AGENTS\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Pre-existing repo-level override directory must not be clobbered.
	repoOverrideDir := filepath.Join(workdir, ".agents", "skills", "go")
	if err := os.MkdirAll(repoOverrideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	overrideFile := filepath.Join(repoOverrideDir, "SKILL.md")
	if err := os.WriteFile(overrideFile, []byte("custom org/repo go skill"), 0o644); err != nil {
		t.Fatal(err)
	}

	synced, err := Sync([]string{"rust", "go", "rust"}, workdir, cacheRoot)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if !reflect.DeepEqual(synced, []string{"go", "rust"}) {
		t.Fatalf("synced = %v, want [go rust]", synced)
	}

	// Only requested packs are materialised in cacheRoot.
	entries, err := os.ReadDir(cacheRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 cached packs, got %d", len(entries))
	}

	// Symlinks created in .agents/skills and .claude/skills for rust.
	for _, root := range []string{".agents/skills", ".claude/skills"} {
		link := filepath.Join(workdir, root, "rust")
		info, lErr := os.Lstat(link)
		if lErr != nil {
			t.Fatalf("Lstat %s: %v", link, lErr)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("expected %s to be a symlink", link)
		}
		target, rErr := os.Readlink(link)
		if rErr != nil || target != filepath.Join(cacheRoot, "rust") {
			t.Fatalf("symlink %s target = %q, err = %v", link, target, rErr)
		}
	}

	// Existing repo-level override for "go" in .agents/skills/go preserved.
	gotOverride, err := os.ReadFile(overrideFile)
	if err != nil || string(gotOverride) != "custom org/repo go skill" {
		t.Fatalf("repo override was clobbered: %q, err=%v", string(gotOverride), err)
	}

	// Second Sync call is idempotent.
	synced2, err := Sync([]string{"go", "rust"}, workdir, cacheRoot)
	if err != nil {
		t.Fatalf("second Sync: %v", err)
	}
	if !reflect.DeepEqual(synced2, []string{"go", "rust"}) {
		t.Fatalf("second synced = %v, want [go rust]", synced2)
	}

	// AGENTS.md untouched.
	gotAgents, err := os.ReadFile(agentsMD)
	if err != nil || string(gotAgents) != "# Repo AGENTS\n" {
		t.Fatalf("AGENTS.md modified: %q, err=%v", string(gotAgents), err)
	}

	// Path-traversal and unknown names rejected.
	for _, bad := range []string{"../evil", "go/../../etc", "", "unknown-skill", ".hidden"} {
		if _, badErr := Sync([]string{bad}, workdir, cacheRoot); badErr == nil {
			t.Fatalf("expected error for invalid skill name %q", bad)
		}
	}
}
