package session

import (
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultLayoutsValidate(t *testing.T) {
	t.Parallel()
	if err := ValidateLayout(DefaultCoSLayout(), RequiredCoSPanes); err != nil {
		t.Fatalf("DefaultCoSLayout() failed validation: %v", err)
	}
	if err := ValidateLayout(DefaultPMLayout(), RequiredPMPanes); err != nil {
		t.Fatalf("DefaultPMLayout() failed validation: %v", err)
	}
}

func TestLoadLayoutConfig_ZeroConfigDefaults(t *testing.T) {
	t.Parallel()
	workdir := t.TempDir()
	home := t.TempDir()

	cfg, err := LoadLayoutConfig(workdir, home, func(string) string { return "" })
	if err != nil {
		t.Fatalf("LoadLayoutConfig failed: %v", err)
	}
	if cfg.CoS.Percent != 30 || cfg.CoS.Direction != "horizontal" {
		t.Fatalf("unexpected default CoS root: %+v", cfg.CoS)
	}
	if cfg.PM.Percent != 45 || cfg.PM.Direction != "horizontal" {
		t.Fatalf("unexpected default PM root: %+v", cfg.PM)
	}
}

func TestLoadLayoutConfig_PrecedenceAndPartialOverrides(t *testing.T) {
	t.Parallel()
	workdir := t.TempDir()
	home := t.TempDir()
	xdg := filepath.Join(home, "xdg-cfg")

	// User config overrides only PM (using short direction "h"/"v").
	userPath := filepath.Join(xdg, "bsq", "layout.json")
	if err := os.MkdirAll(filepath.Dir(userPath), 0o755); err != nil {
		t.Fatal(err)
	}
	userJSON := `{
  "pm": {
    "direction": "h",
    "percent": 35,
    "before": { "pane": "orchestrator" },
    "after": {
      "direction": "v",
      "percent": 60,
      "before": { "pane": "fleet" },
      "after": {
        "direction": "h",
        "percent": 50,
        "before": { "pane": "prs" },
        "after": { "pane": "issues" }
      }
    }
  }
}`
	if err := os.WriteFile(userPath, []byte(userJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	// Repo config overrides only CoS.
	repoPath := filepath.Join(workdir, ".bsq", "layout.json")
	if err := os.MkdirAll(filepath.Dir(repoPath), 0o755); err != nil {
		t.Fatal(err)
	}
	repoJSON := `{
  "cos": {
    "direction": "horizontal",
    "percent": 25,
    "before": { "pane": "orchestrator" },
    "after": {
      "direction": "vertical",
      "percent": 75,
      "before": { "pane": "agents" },
      "after": {
        "direction": "horizontal",
        "percent": 55,
        "before": { "pane": "prs" },
        "after": { "pane": "tests" }
      }
    }
  }
}`
	if err := os.WriteFile(repoPath, []byte(repoJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	getenv := func(k string) string {
		if k == "XDG_CONFIG_HOME" {
			return xdg
		}
		return ""
	}
	cfg, err := LoadLayoutConfig(workdir, home, getenv)
	if err != nil {
		t.Fatalf("LoadLayoutConfig failed: %v", err)
	}
	if cfg.CoS.Percent != 25 {
		t.Fatalf("expected repo CoS percent 25, got %v", cfg.CoS.Percent)
	}
	if cfg.PM.Percent != 35 {
		t.Fatalf("expected user PM percent 35, got %v", cfg.PM.Percent)
	}

	// Repo CoS override should take precedence over user CoS override.
	userBothJSON := `{
  "cos": {
    "direction": "horizontal",
    "percent": 40,
    "before": { "pane": "orchestrator" },
    "after": {
      "direction": "vertical",
      "percent": 60,
      "before": { "pane": "agents" },
      "after": {
        "direction": "horizontal",
        "percent": 50,
        "before": { "pane": "prs" },
        "after": { "pane": "tests" }
      }
    }
  },
  "pm": {
    "direction": "h",
    "percent": 35,
    "before": { "pane": "orchestrator" },
    "after": {
      "direction": "v",
      "percent": 60,
      "before": { "pane": "fleet" },
      "after": {
        "direction": "h",
        "percent": 50,
        "before": { "pane": "prs" },
        "after": { "pane": "issues" }
      }
    }
  }
}`
	if err := os.WriteFile(userPath, []byte(userBothJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err = LoadLayoutConfig(workdir, home, getenv)
	if err != nil {
		t.Fatalf("LoadLayoutConfig failed: %v", err)
	}
	if cfg.CoS.Percent != 25 {
		t.Fatalf("expected repo CoS percent 25 to beat user 40, got %v", cfg.CoS.Percent)
	}
	if cfg.PM.Percent != 35 {
		t.Fatalf("expected user PM percent 35, got %v", cfg.PM.Percent)
	}
}

func TestValidateLayout_Errors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		node LayoutNode
		want string
	}{
		{
			name: "percent too low",
			node: LayoutNode{
				Direction: "horizontal",
				Percent:   5,
				Before:    &LayoutNode{Pane: "orchestrator"},
				After:     &LayoutNode{Pane: "agents"},
			},
			want: "out of bounds",
		},
		{
			name: "percent too high",
			node: LayoutNode{
				Direction: "horizontal",
				Percent:   95,
				Before:    &LayoutNode{Pane: "orchestrator"},
				After:     &LayoutNode{Pane: "agents"},
			},
			want: "out of bounds",
		},
		{
			name: "invalid direction",
			node: LayoutNode{
				Direction: "diagonal",
				Percent:   50,
				Before:    &LayoutNode{Pane: "orchestrator"},
				After:     &LayoutNode{Pane: "agents"},
			},
			want: "invalid split direction",
		},
		{
			name: "duplicate pane",
			node: LayoutNode{
				Direction: "horizontal",
				Percent:   30,
				Before:    &LayoutNode{Pane: "orchestrator"},
				After: &LayoutNode{
					Direction: "vertical",
					Percent:   68,
					Before:    &LayoutNode{Pane: "orchestrator"},
					After: &LayoutNode{
						Direction: "horizontal",
						Percent:   50,
						Before:    &LayoutNode{Pane: "prs"},
						After:     &LayoutNode{Pane: "tests"},
					},
				},
			},
			want: "duplicate pane",
		},
		{
			name: "unknown pane",
			node: LayoutNode{
				Direction: "horizontal",
				Percent:   30,
				Before:    &LayoutNode{Pane: "bogus"},
				After:     &LayoutNode{Pane: "agents"},
			},
			want: "unknown pane",
		},
		{
			name: "missing required pane",
			node: LayoutNode{
				Direction: "horizontal",
				Percent:   30,
				Before:    &LayoutNode{Pane: "orchestrator"},
				After:     &LayoutNode{Pane: "agents"},
			},
			want: "missing required pane",
		},
		{
			name: "pane and split fields combined",
			node: LayoutNode{
				Pane:      "orchestrator",
				Direction: "horizontal",
				Percent:   30,
			},
			want: "cannot also define split fields",
		},
		{
			name: "missing child",
			node: LayoutNode{
				Direction: "horizontal",
				Percent:   30,
				Before:    &LayoutNode{Pane: "orchestrator"},
			},
			want: "both before and after",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateLayout(tc.node, RequiredCoSPanes)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestLoadLayoutConfig_MalformedJSONAndRunUpFailFast(t *testing.T) {
	t.Parallel()
	workdir := t.TempDir()
	layoutPath := filepath.Join(workdir, ".bsq", "layout.json")
	if err := os.MkdirAll(filepath.Dir(layoutPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(layoutPath, []byte(`{"cos": {bad json`), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := LoadLayoutConfig(workdir, t.TempDir(), func(string) string { return "" }); err == nil || !strings.Contains(err.Error(), "parse layout config") {
		t.Fatalf("expected parse layout config error, got %v", err)
	}

	err := RunUp(UpOptions{
		Backend: bsq.BackendAgy,
		Workdir: workdir,
		HomeDir: t.TempDir(),
		Getenv:  func(string) string { return "" },
	})
	if err == nil || !strings.Contains(err.Error(), "parse layout config") {
		t.Fatalf("expected RunUp to fail fast on malformed layout.json, got %v", err)
	}
}

func TestBuildSessionCreateRequest_CustomLayoutOverride(t *testing.T) {
	t.Parallel()
	workdir := t.TempDir()
	layoutPath := filepath.Join(workdir, ".bsq", "layout.json")
	if err := os.MkdirAll(filepath.Dir(layoutPath), 0o755); err != nil {
		t.Fatal(err)
	}
	custom := `{
  "cos": {
    "direction": "h",
    "percent": 25,
    "before": { "pane": "orchestrator" },
    "after": {
      "direction": "v",
      "percent": 70,
      "before": { "pane": "agents" },
      "after": {
        "direction": "h",
        "percent": 60,
        "before": { "pane": "tests" },
        "after": { "pane": "prs" }
      }
    }
  },
  "pm": {
    "direction": "h",
    "percent": 32,
    "before": { "pane": "orchestrator" },
    "after": {
      "direction": "v",
      "percent": 65,
      "before": { "pane": "fleet" },
      "after": {
        "direction": "h",
        "percent": 50,
        "before": { "pane": "issues" },
        "after": { "pane": "prs" }
      }
    }
  }
}`
	if err := os.WriteFile(layoutPath, []byte(custom), 0o644); err != nil {
		t.Fatal(err)
	}

	opts := UpOptions{
		HomeDir: t.TempDir(),
		Getenv:  func(string) string { return "" },
	}
	cosReq := BuildSessionCreateRequest(opts, "BS-Custom", workdir, "bsq", "neon", "neon", "hydrogen", "", bsq.BackendAgy, bsq.MergePolicyAuto)
	outer := cosReq.InitialWindows[0].Layout.Split
	if outer.Direction != "horizontal" || outer.Ratio != 0.25 {
		t.Fatalf("unexpected CoS outer split: %+v", outer)
	}
	lower := outer.After.Split.After.Split
	if lower.Ratio != 0.60 || lower.Before.Block.Label != "tests" || lower.After.Block.Label != "prs" {
		t.Fatalf("unexpected CoS lower split: %+v", lower)
	}

	pmOpts := UpOptions{
		Project: "demo",
		HomeDir: t.TempDir(),
		Getenv:  func(string) string { return "" },
	}
	pmReq := BuildPMSessionCreateRequest(pmOpts, "BS-PM-demo", workdir, "bsq", "neon", "", bsq.BackendAgy)
	pmOuter := pmReq.InitialWindows[0].Layout.Split
	if pmOuter.Direction != "horizontal" || pmOuter.Ratio != 0.32 {
		t.Fatalf("unexpected PM outer split: %+v", pmOuter)
	}
	pmLower := pmOuter.After.Split.After.Split
	if pmLower.Before.Block.Label != "issues" || pmLower.After.Block.Label != "prs" {
		t.Fatalf("unexpected PM lower split: %+v", pmLower)
	}
}
