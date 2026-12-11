package bsq

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestProjectTeamEnvPath(t *testing.T) {
	home := filepath.Join("/tmp", "home-alice")
	xdg := filepath.Join("/tmp", "xdg-config")

	if got := ProjectTeamEnvPath("", home, nil); got != "" {
		t.Fatalf("empty project path = %q, want empty", got)
	}
	if got := ProjectTeamEnvPath("bad project", home, nil); got != "" {
		t.Fatalf("invalid project path = %q, want empty", got)
	}

	gotDefault := ProjectTeamEnvPath("acme", home, func(string) string { return "" })
	wantDefault := filepath.Join(home, ".config", "bsq", "projects", "acme.env")
	if gotDefault != wantDefault {
		t.Fatalf("default ProjectTeamEnvPath = %q, want %q", gotDefault, wantDefault)
	}

	gotXDG := ProjectTeamEnvPath("acme", home, func(k string) string {
		if k == "XDG_CONFIG_HOME" {
			return xdg
		}
		return ""
	})
	wantXDG := filepath.Join(xdg, "bsq", "projects", "acme.env")
	if gotXDG != wantXDG {
		t.Fatalf("XDG ProjectTeamEnvPath = %q, want %q", gotXDG, wantXDG)
	}
}

func TestDeriveDefaultProjectName(t *testing.T) {
	cases := []struct {
		name    string
		workdir string
		want    string
	}{
		{name: "normal", workdir: "/tmp/acme-api", want: "acme-api"},
		{name: "spaces and special chars", workdir: "/tmp/My Cool App!@#", want: "My-Cool-App"},
		{name: "leading dots and dashes", workdir: "/tmp/...---web---...", want: "web"},
		{name: "only symbols fallback", workdir: "/tmp/@@@", want: "project"},
		{name: "empty uses cwd", workdir: "", want: DeriveDefaultProjectName(".")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := DeriveDefaultProjectName(tc.workdir)
			if got != tc.want {
				t.Fatalf("DeriveDefaultProjectName(%q) = %q, want %q", tc.workdir, got, tc.want)
			}
			if err := ValidateProjectName(got); err != nil {
				t.Fatalf("DeriveDefaultProjectName(%q) = %q failed ValidateProjectName: %v", tc.workdir, got, err)
			}
		})
	}
}

func TestParseTeamRosterFileMultiRoleSortingAndResolution(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	repoBase := filepath.Join(root, "workspace", "api")
	spaceDir := filepath.Join(home, "My Projects", "web")
	docsDir := filepath.Join(root, "docs")

	for _, dir := range []string{repoBase, spaceDir, docsDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	envPath := filepath.Join(root, "team.env")
	content := strings.Join([]string{
		"# Codified project team roster",
		"UNRELATED_KEY=ignored",
		`BSQ_TEAM_10="name=docs dir=\"` + docsDir + `\" acorn=press mode=on_demand"`,
		`export BSQ_TEAM_1="name=api dir=. cos_model=gemini-4-neon-medium cto_model=gemini-4-neon-high worker_model=gemini-4-hydrogen-medium yolo=true backend=agy merge_policy=ci-green test_cmd=\"go test ./...\""`,
		`BSQ_TEAM_2='name=web dir="~/My Projects/web" acorn=software-architect mode=ON_DEMAND yolo=0 backend=claude merge_policy=human-approval'`,
		`FLIGHTDECK_TEAM_2="name=legacy-web dir=."`,
		`FLIGHTDECK_TEAM_3="name=security dir=. acorn=threat-model mode=always_on"`,
	}, "\n")
	if err := os.WriteFile(envPath, []byte(content), 0o644); err != nil {
		t.Fatalf("write env file: %v", err)
	}

	roster, err := ParseTeamRosterFile(envPath, repoBase, home)
	if err != nil {
		t.Fatalf("ParseTeamRosterFile: %v", err)
	}

	if roster.SourcePath != envPath {
		t.Fatalf("SourcePath = %q, want %q", roster.SourcePath, envPath)
	}
	if len(roster.Members) != 4 {
		t.Fatalf("len(Members) = %d, want 4", len(roster.Members))
	}

	// Verify numeric sorting: 1, 2, 3, 10 (BSQ_TEAM_2 overrides FLIGHTDECK_TEAM_2).
	gotNames := []string{
		roster.Members[0].Name,
		roster.Members[1].Name,
		roster.Members[2].Name,
		roster.Members[3].Name,
	}
	wantNames := []string{"api", "web", "security", "docs"}
	if !reflect.DeepEqual(gotNames, wantNames) {
		t.Fatalf("sorted member names = %v, want %v", gotNames, wantNames)
	}

	api := roster.Members[0]
	if api.Dir != repoBase || api.RawDir != "." {
		t.Fatalf("api dir = (%q, raw %q), want (%q, %q)", api.Dir, api.RawDir, repoBase, ".")
	}
	if api.Mode != TeamMemberModeAlwaysOn || api.EffectiveMode() != TeamMemberModeAlwaysOn {
		t.Fatalf("api default mode = %q, want %q", api.Mode, TeamMemberModeAlwaysOn)
	}
	if api.CosModel != "gemini-4-neon-medium" || api.CtoModel != "gemini-4-neon-high" || api.WorkerModel != "gemini-4-hydrogen-medium" {
		t.Fatalf("api models unexpected: %+v", api)
	}
	if api.YOLO == nil || !*api.YOLO {
		t.Fatalf("api YOLO = %v, want true", api.YOLO)
	}
	if api.Backend != BackendAgy || api.MergePolicy != MergePolicyCIGreen || api.TestCmd != "go test ./..." {
		t.Fatalf("api overrides unexpected: %+v", api)
	}

	web := roster.Members[1]
	if web.Dir != spaceDir {
		t.Fatalf("web tilde-expanded dir = %q, want %q", web.Dir, spaceDir)
	}
	if web.Acorn != "software-architect" || web.Mode != TeamMemberModeOnDemand {
		t.Fatalf("web acorn/mode = (%q, %q), want (software-architect, on_demand)", web.Acorn, web.Mode)
	}
	if web.YOLO == nil || *web.YOLO {
		t.Fatalf("web YOLO = %v, want false", web.YOLO)
	}
	if web.Backend != BackendClaude || web.MergePolicy != MergePolicyHumanApproval {
		t.Fatalf("web backend/merge_policy = (%q, %q)", web.Backend, web.MergePolicy)
	}

	sec := roster.Members[2]
	if sec.Acorn != "threat-model" || sec.Mode != TeamMemberModeAlwaysOn {
		t.Fatalf("security acorn/mode = (%q, %q)", sec.Acorn, sec.Mode)
	}

	docs := roster.Members[3]
	if docs.Acorn != "press" || docs.Mode != TeamMemberModeOnDemand || docs.Dir != docsDir {
		t.Fatalf("docs unexpected: %+v", docs)
	}

	if err := ValidateTeamRoster(roster, TeamLoadOptions{Workdir: repoBase, HomeDir: home}); err != nil {
		t.Fatalf("ValidateTeamRoster: %v", err)
	}
}

func TestParseTeamRosterFileErrors(t *testing.T) {
	root := t.TempDir()
	cases := []struct {
		name    string
		content string
		wantErr string
	}{
		{name: "zero index", content: `BSQ_TEAM_0="name=app dir=."`, wantErr: "index must be >= 1"},
		{name: "alpha index", content: `BSQ_TEAM_abc="name=app dir=."`, wantErr: "positive integer"},
		{name: "duplicate index", content: "BSQ_TEAM_1=\"name=a dir=.\"\nBSQ_TEAM_1=\"name=b dir=.\"", wantErr: "duplicate BSQ_TEAM_1"},
		{name: "unknown key", content: `BSQ_TEAM_1="name=app dir=. foo=bar"`, wantErr: `unknown field "foo"`},
		{name: "missing equals", content: `BSQ_TEAM_1="name=app broken"`, wantErr: "expected key=value"},
		{name: "invalid yolo", content: `BSQ_TEAM_1="name=app dir=. yolo=maybe"`, wantErr: "invalid yolo boolean"},
		{name: "invalid backend acp", content: `BSQ_TEAM_1="name=app dir=. backend=acp"`, wantErr: "not supported for interactive Rex tabs"},
		{name: "invalid merge policy", content: `BSQ_TEAM_1="name=app dir=. merge_policy=yolo"`, wantErr: "invalid merge policy"},
		{name: "invalid mode", content: `BSQ_TEAM_1="name=app dir=. mode=lazy"`, wantErr: "invalid mode"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(root, strings.ReplaceAll(tc.name, " ", "_")+".env")
			if err := os.WriteFile(p, []byte(tc.content), 0o644); err != nil {
				t.Fatalf("write env: %v", err)
			}
			_, err := ParseTeamRosterFile(p, root, root)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ParseTeamRosterFile error = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

func TestValidateTeamRosterErrors(t *testing.T) {
	root := t.TempDir()
	filePath := filepath.Join(root, "not-a-dir.txt")
	if err := os.WriteFile(filePath, []byte("hi"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}

	cases := []struct {
		name    string
		members []TeamMember
		wantErr string
	}{
		{
			name:    "missing name",
			members: []TeamMember{{Dir: root}},
			wantErr: "name is required",
		},
		{
			name:    "reserved pm name",
			members: []TeamMember{{Name: "PM", Dir: root}},
			wantErr: "reserved",
		},
		{
			name:    "duplicate name case-insensitive",
			members: []TeamMember{{Name: "App", Dir: root}, {Name: "app", Dir: root}},
			wantErr: "duplicate team member name",
		},
		{
			name:    "missing dir",
			members: []TeamMember{{Name: "app"}},
			wantErr: "dir is required",
		},
		{
			name:    "non-existent dir",
			members: []TeamMember{{Name: "app", Dir: filepath.Join(root, "missing")}},
			wantErr: "no such file or directory",
		},
		{
			name:    "file instead of dir",
			members: []TeamMember{{Name: "app", Dir: filePath}},
			wantErr: "not a directory",
		},
		{
			name:    "non-existent acorn",
			members: []TeamMember{{Name: "app", Dir: root, Acorn: "does-not-exist-acorn"}},
			wantErr: "invalid acorn",
		},
		{
			name:    "invalid backend acp",
			members: []TeamMember{{Name: "app", Dir: root, Backend: BackendACP}},
			wantErr: "not supported",
		},
		{
			name:    "invalid mode",
			members: []TeamMember{{Name: "app", Dir: root, Mode: TeamMemberMode("background")}},
			wantErr: "invalid mode",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateTeamRoster(TeamRoster{Members: tc.members}, TeamLoadOptions{Workdir: root, HomeDir: root})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ValidateTeamRoster error = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

func TestLoadTeamRosterPrecedence(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	workdir := filepath.Join(root, "repo")
	if err := os.MkdirAll(workdir, 0o755); err != nil {
		t.Fatalf("mkdir workdir: %v", err)
	}

	// 1. Empty roster when no file defines team entries.
	emptyRoster, err := LoadTeamRoster(TeamLoadOptions{Project: "acme", Workdir: workdir, HomeDir: home, Getenv: func(string) string { return "" }})
	if err != nil {
		t.Fatalf("LoadTeamRoster empty: %v", err)
	}
	if len(emptyRoster.Members) != 0 {
		t.Fatalf("expected empty roster, got %d members", len(emptyRoster.Members))
	}

	// 2. Fallback order: bsq.env > .bsq.env > .flightdeck.env.
	legacyEnv := filepath.Join(workdir, ".flightdeck.env")
	if err := os.WriteFile(legacyEnv, []byte(`BSQ_TEAM_1="name=from-legacy dir=."`), 0o644); err != nil {
		t.Fatalf("write legacy env: %v", err)
	}
	r, err := LoadTeamRoster(TeamLoadOptions{Project: "acme", Workdir: workdir, HomeDir: home, Getenv: func(string) string { return "" }})
	if err != nil || len(r.Members) != 1 || r.Members[0].Name != "from-legacy" {
		t.Fatalf("expected .flightdeck.env fallback, got (%+v, %v)", r, err)
	}

	dotBsqEnv := filepath.Join(workdir, ".bsq.env")
	if err := os.WriteFile(dotBsqEnv, []byte(`BSQ_TEAM_1="name=from-dot-bsq dir=."`), 0o644); err != nil {
		t.Fatalf("write .bsq.env: %v", err)
	}
	r, err = LoadTeamRoster(TeamLoadOptions{Project: "acme", Workdir: workdir, HomeDir: home, Getenv: func(string) string { return "" }})
	if err != nil || len(r.Members) != 1 || r.Members[0].Name != "from-dot-bsq" {
		t.Fatalf("expected .bsq.env precedence, got (%+v, %v)", r, err)
	}

	bsqEnv := filepath.Join(workdir, "bsq.env")
	if err := os.WriteFile(bsqEnv, []byte(`BSQ_TEAM_1="name=from-bsq dir=."`), 0o644); err != nil {
		t.Fatalf("write bsq.env: %v", err)
	}
	r, err = LoadTeamRoster(TeamLoadOptions{Project: "acme", Workdir: workdir, HomeDir: home, Getenv: func(string) string { return "" }})
	if err != nil || len(r.Members) != 1 || r.Members[0].Name != "from-bsq" {
		t.Fatalf("expected bsq.env precedence, got (%+v, %v)", r, err)
	}

	// 3. Canonical ~/.config/bsq/projects/<project>.env beats repo-local bsq.env.
	canonPath := ProjectTeamEnvPath("acme", home, func(string) string { return "" })
	if err := os.MkdirAll(filepath.Dir(canonPath), 0o755); err != nil {
		t.Fatalf("mkdir canon dir: %v", err)
	}
	if err := os.WriteFile(canonPath, []byte(`BSQ_TEAM_1="name=from-canonical dir=."`), 0o644); err != nil {
		t.Fatalf("write canon env: %v", err)
	}
	r, err = LoadTeamRoster(TeamLoadOptions{Project: "acme", Workdir: workdir, HomeDir: home, Getenv: func(string) string { return "" }})
	if err != nil || len(r.Members) != 1 || r.Members[0].Name != "from-canonical" {
		t.Fatalf("expected canonical precedence, got (%+v, %v)", r, err)
	}

	// 4. Syntax/validation errors in canonical file are returned immediately.
	if err := os.WriteFile(canonPath, []byte(`BSQ_TEAM_1="name=bad dir=./missing"`), 0o644); err != nil {
		t.Fatalf("write invalid canon env: %v", err)
	}
	if _, err := LoadTeamRoster(TeamLoadOptions{Project: "acme", Workdir: workdir, HomeDir: home, Getenv: func(string) string { return "" }}); err == nil {
		t.Fatal("expected validation error from invalid canonical file, got nil")
	}
}

func TestPlanTabReconciliationAndMemberSummon(t *testing.T) {
	roster := TeamRoster{
		Members: []TeamMember{
			{Name: "api", Mode: TeamMemberModeAlwaysOn},
			{Name: "web"}, // omitted Mode -> EffectiveMode() == always_on
			{Name: "architect", Acorn: "software-architect", Mode: TeamMemberModeOnDemand},
			{Name: "docs", Acorn: "press", Mode: TeamMemberModeOnDemand},
		},
	}

	alwaysOn := roster.AlwaysOnMembers()
	if len(alwaysOn) != 2 || alwaysOn[0].Name != "api" || alwaysOn[1].Name != "web" {
		t.Fatalf("AlwaysOnMembers = %+v, want [api web]", alwaysOn)
	}

	// Fresh start: only always_on members are planned for creation; on_demand skipped.
	fresh := PlanTabReconciliation(roster, []string{"PM"})
	if len(fresh.Kept) != 0 || len(fresh.ToCreate) != 2 {
		t.Fatalf("fresh reconcile = %+v, want 0 kept, 2 toCreate", fresh)
	}

	// Partial live (case-insensitive): api already live, web missing; on_demand still skipped.
	partial := PlanTabReconciliation(roster, []string{"pm", " API "})
	if len(partial.Kept) != 1 || partial.Kept[0].Name != "api" {
		t.Fatalf("partial Kept = %+v, want [api]", partial.Kept)
	}
	if len(partial.ToCreate) != 1 || partial.ToCreate[0].Name != "web" {
		t.Fatalf("partial ToCreate = %+v, want [web]", partial.ToCreate)
	}

	// All always_on live.
	allLive := PlanTabReconciliation(roster, []string{"pm", "api", "web"})
	if len(allLive.Kept) != 2 || len(allLive.ToCreate) != 0 {
		t.Fatalf("allLive reconcile = %+v, want 2 kept, 0 toCreate", allLive)
	}

	// LookupMember + PlanMemberSummon.
	m, alreadyLive, err := PlanMemberSummon(roster, " Architect ", []string{"pm", "api"})
	if err != nil || alreadyLive || m.Name != "architect" {
		t.Fatalf("PlanMemberSummon fresh = (%+v, %v, %v)", m, alreadyLive, err)
	}
	m, alreadyLive, err = PlanMemberSummon(roster, "docs", []string{"pm", "DOCS"})
	if err != nil || !alreadyLive || m.Name != "docs" {
		t.Fatalf("PlanMemberSummon alreadyLive = (%+v, %v, %v)", m, alreadyLive, err)
	}
	if _, _, err := PlanMemberSummon(roster, "unknown", []string{"pm"}); err == nil {
		t.Fatal("expected error for unknown member")
	}
	if _, _, err := PlanMemberSummon(roster, "  ", []string{"pm"}); err == nil {
		t.Fatal("expected error for empty member name")
	}
}

func TestIsRefreshablePaneAndPlanNonAgentPaneRefresh(t *testing.T) {
	for _, label := range []string{"fleet", "PRS", " issues ", "Agents", "tests"} {
		if !IsRefreshablePane(label) {
			t.Fatalf("IsRefreshablePane(%q) = false, want true", label)
		}
	}
	for _, label := range []string{"orchestrator", "ORCHESTRATOR", "shell", "terminal", ""} {
		if IsRefreshablePane(label) {
			t.Fatalf("IsRefreshablePane(%q) = true, want false", label)
		}
	}

	var view rexViewResponse
	view.Windows = append(view.Windows, struct {
		WindowID       string `json:"window_id"`
		Label          string `json:"label"`
		FocusedBlockID string `json:"focused_block_id"`
		Layers         []struct {
			LayerID string     `json:"layer_id"`
			Kind    string     `json:"kind"`
			State   string     `json:"state"`
			Bounds  [4]float64 `json:"bounds"`
			Blocks  []struct {
				BlockID string `json:"block_id"`
				Label   string `json:"label"`
			} `json:"blocks"`
		} `json:"layers"`
	}{
		WindowID: "win-pm",
		Label:    "pm",
		Layers: []struct {
			LayerID string     `json:"layer_id"`
			Kind    string     `json:"kind"`
			State   string     `json:"state"`
			Bounds  [4]float64 `json:"bounds"`
			Blocks  []struct {
				BlockID string `json:"block_id"`
				Label   string `json:"label"`
			} `json:"blocks"`
		}{
			{
				LayerID: "layer-1",
				Blocks: []struct {
					BlockID string `json:"block_id"`
					Label   string `json:"label"`
				}{
					{BlockID: "b-orch-pm", Label: "orchestrator"},
					{BlockID: "b-fleet", Label: "fleet"},
					{BlockID: "b-issues", Label: "issues"},
				},
			},
		},
	})
	view.Windows = append(view.Windows, struct {
		WindowID       string `json:"window_id"`
		Label          string `json:"label"`
		FocusedBlockID string `json:"focused_block_id"`
		Layers         []struct {
			LayerID string     `json:"layer_id"`
			Kind    string     `json:"kind"`
			State   string     `json:"state"`
			Bounds  [4]float64 `json:"bounds"`
			Blocks  []struct {
				BlockID string `json:"block_id"`
				Label   string `json:"label"`
			} `json:"blocks"`
		} `json:"layers"`
	}{
		WindowID: "win-api",
		Label:    "api",
		Layers: []struct {
			LayerID string     `json:"layer_id"`
			Kind    string     `json:"kind"`
			State   string     `json:"state"`
			Bounds  [4]float64 `json:"bounds"`
			Blocks  []struct {
				BlockID string `json:"block_id"`
				Label   string `json:"label"`
			} `json:"blocks"`
		}{
			{
				LayerID: "layer-2",
				Blocks: []struct {
					BlockID string `json:"block_id"`
					Label   string `json:"label"`
				}{
					{BlockID: "b-orch-api", Label: "orchestrator"},
					{BlockID: "b-agents", Label: "agents"},
					{BlockID: "b-prs", Label: "prs"},
					{BlockID: "b-tests", Label: "tests"},
				},
			},
		},
	})

	targets := PlanNonAgentPaneRefresh(view)
	if len(targets) != 5 {
		t.Fatalf("len(targets) = %d, want 5 (%+v)", len(targets), targets)
	}
	for _, tgt := range targets {
		if strings.EqualFold(tgt.PaneLabel, "orchestrator") {
			t.Fatalf("orchestrator pane must never be included in refresh targets: %+v", tgt)
		}
		if tgt.WindowID == "win-pm" && !tgt.IsPMWindow {
			t.Fatalf("expected IsPMWindow=true for %+v", tgt)
		}
		if tgt.WindowID == "win-api" && tgt.IsPMWindow {
			t.Fatalf("expected IsPMWindow=false for %+v", tgt)
		}
	}
}
