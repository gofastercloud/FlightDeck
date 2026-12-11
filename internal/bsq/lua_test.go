package bsq

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/rexosc"
)

func TestRexLuaModuleContents(t *testing.T) {
	if strings.TrimSpace(RexLuaModule) == "" {
		t.Fatal("embedded RexLuaModule is empty")
	}
	if strings.TrimSpace(RexLuaCompatModule) == "" {
		t.Fatal("embedded RexLuaCompatModule is empty")
	}
	if !strings.Contains(RexLuaCompatModule, `return require("bordersquirrel")`) {
		t.Fatal("RexLuaCompatModule must forward to bordersquirrel")
	}

	if !strings.Contains(RexLuaModule, `rex.set("resume.trust.bordersquirrel"`) {
		t.Fatal("RexLuaModule missing resume.trust.bordersquirrel registration")
	}
	if !strings.Contains(RexLuaModule, `rex.set("resume.trust.flightdeck"`) {
		t.Fatal("RexLuaModule missing resume.trust.flightdeck registration")
	}

	// Ensure all flags from both BorderSquirrelResumeTrustLua and FlightDeckResumeTrustLua
	// are present in bordersquirrel.lua.
	flagRe := regexp.MustCompile(`\["(--[a-z0-9-]+)"\]`)
	for _, snippet := range []string{rexosc.BorderSquirrelResumeTrustLua, rexosc.FlightDeckResumeTrustLua} {
		for _, m := range flagRe.FindAllStringSubmatch(snippet, -1) {
			flag := m[1]
			if !strings.Contains(RexLuaModule, `["`+flag+`"]`) {
				t.Errorf("RexLuaModule missing resume trust flag %q", flag)
			}
		}
	}

	expectedActions := []string{
		"bordersquirrel_escalations",
		"bordersquirrel_workspaces",
		"bordersquirrel_launch_yolo",
		"bordersquirrel_refresh_tests",
		"bordersquirrel_refresh_prs",
		"bordersquirrel_refresh_issues",
		"bordersquirrel_refresh_all",
		"bordersquirrel_review_toggle",
		"bordersquirrel_review_close",
		"bordersquirrel_rotate_cto",
		"bordersquirrel_clip_drawer",
		"bordersquirrel_clip_last_response",
		"bordersquirrel_fleet_board",
		"bordersquirrel_reset_orchestrator",
		"bordersquirrel_promote_project",
		"bordersquirrel_shortcuts",
	}
	for _, action := range expectedActions {
		if !strings.Contains(RexLuaModule, `name = "`+action+`"`) {
			t.Errorf("RexLuaModule missing canonical action %q", action)
		}
		legacy := strings.Replace(action, "bordersquirrel_", "flightdeck_", 1)
		if !strings.Contains(RexLuaModule, `"`+legacy+`"`) {
			t.Errorf("RexLuaModule missing legacy alias %q", legacy)
		}
	}

	for _, needle := range []string{
		`local bsq_bin = "bsq"`,
		`["--project"]`,
		`["--yolo"]`,
		`"--yolo"`,
		`"__new_yolo__"`,
		`category = "BorderSquirrel"`,
		`title = "BorderSquirrel: Keyboard Shortcuts…"`,
		`os.getenv("BSQ_SESSION")`,
		`os.getenv("FLIGHTDECK_SESSION")`,
		`rex.bind(mode_name .. "/y", "bordersquirrel_launch_yolo")`,
		`rex.bind(mode_name .. "/s", "bordersquirrel_clip_drawer")`,
		`rex.bind(mode_name .. "/l", "bordersquirrel_clip_last_response")`,
		`rex.bind(mode_name .. "/b", "bordersquirrel_fleet_board")`,
		`rex.bind(mode_name .. "/i", "bordersquirrel_refresh_issues")`,
		`rex.bind(mode_name .. "/o", "bordersquirrel_reset_orchestrator")`,
		`rex.bind(mode_name .. "/h", "bordersquirrel_shortcuts")`,
		`bind_mode_keys("bordersquirrel")`,
		`bind_mode_keys("flightdeck")`,
		`current_resume_dir`,
		`discover_repos`,
		`"~/Code"`,
		`"find"`,
		`"-maxdepth"`,
		`".git"`,
		`"-prune"`,
		`contract_tilde`,
		`"__custom__"`,
		`"Enter custom path…"`,
		`r.ok`,
		`r.stderr`,
		`r.stdout`,
		`"BorderSquirrel Launch Failed"`,
		`"BorderSquirrel Promote Failed"`,
		`"BorderSquirrel Workspaces"`,
		`is_managed_session`,
		`"BS-"`,
		`"FD-"`,
		`"BS-PM-"`,
		`"FD-PM-"`,
		`error(`,
	} {
		if !strings.Contains(RexLuaModule, needle) {
			t.Errorf("RexLuaModule missing %s", needle)
		}
	}

	if !strings.Contains(RexLuaModule, `local current_leader = "ctrl+alt+d"`) {
		t.Error(`RexLuaModule missing default leader local current_leader = "ctrl+alt+d"`)
	}
	if strings.Contains(RexLuaModule, `"alt+cmd+d"`) {
		t.Error(`RexLuaModule must not contain legacy default leader "alt+cmd+d"`)
	}

	if !strings.Contains(RexLuaModule, `rex.mode(mode_name, { exclusive = true })`) {
		t.Error(`RexLuaModule missing rex.mode(mode_name, { exclusive = true })`)
	}

	for _, forbidden := range []string{"io.popen", "os.execute", "pcall(", "xpcall(", "com.superlogical.terminal.input", "prompt =", "default ="} {
		if strings.Contains(RexLuaModule, forbidden) {
			t.Errorf("RexLuaModule must not contain %q", forbidden)
		}
	}

	validIcons := map[string]bool{
		"document": true, "folder": true, "branch": true, "terminal": true,
		"code": true, "server": true, "database": true, "package": true,
		"globe": true, "link": true, "person": true, "tag": true,
		"clock": true, "star": true, "gear": true, "plus": true,
	}
	iconRe := regexp.MustCompile(`icon\s*=\s*"([a-z0-9_-]+)"`)
	for _, m := range iconRe.FindAllStringSubmatch(RexLuaModule, -1) {
		if !validIcons[m[1]] {
			t.Errorf("RexLuaModule uses unsupported rex.ui.pick icon %q", m[1])
		}
	}
}

func TestRexConfigDir(t *testing.T) {
	home := filepath.Join(string(filepath.Separator), "Users", "alice")
	if got, want := RexConfigDir(home, ""), filepath.Join(home, ".config", "rex"); got != want {
		t.Errorf("RexConfigDir(%q, %q) = %q, want %q", home, "", got, want)
	}
	xdg := filepath.Join(string(filepath.Separator), "tmp", "xdg-config")
	if got, want := RexConfigDir(home, xdg), filepath.Join(xdg, "rex"); got != want {
		t.Errorf("RexConfigDir(%q, %q) = %q, want %q", home, xdg, got, want)
	}
}

func TestInstallRexLuaModule_DoesNotTouchInitLua(t *testing.T) {
	home := t.TempDir()
	xdg := filepath.Join(t.TempDir(), "xdg")

	// Case 1: init.lua absent — InstallRexLuaModule must install both
	// bordersquirrel.lua and the flightdeck.lua compat shim without creating init.lua.
	dst, err := InstallRexLuaModule(home, xdg)
	if err != nil {
		t.Fatalf("InstallRexLuaModule failed: %v", err)
	}
	wantDst := filepath.Join(xdg, "rex", "bordersquirrel.lua")
	if dst != wantDst {
		t.Fatalf("dst = %q, want %q", dst, wantDst)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read installed module: %v", err)
	}
	if string(got) != RexLuaModule {
		t.Fatalf("installed module content mismatch")
	}

	compatDst := filepath.Join(xdg, "rex", "flightdeck.lua")
	gotCompat, err := os.ReadFile(compatDst)
	if err != nil {
		t.Fatalf("read installed compat module: %v", err)
	}
	if string(gotCompat) != RexLuaCompatModule {
		t.Fatalf("installed compat module content mismatch")
	}

	initPath := filepath.Join(xdg, "rex", "init.lua")
	if _, err := os.Stat(initPath); !os.IsNotExist(err) {
		t.Fatalf("InstallRexLuaModule must not create %s", initPath)
	}

	// Case 2: init.lua exists — InstallRexLuaModule must preserve it verbatim.
	customInit := "-- user init.lua\nlocal x = 1\n"
	if err := os.WriteFile(initPath, []byte(customInit), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallRexLuaModule(home, xdg); err != nil {
		t.Fatalf("re-install failed: %v", err)
	}
	afterInit, err := os.ReadFile(initPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterInit) != customInit {
		t.Fatalf("init.lua was modified: got %q, want %q", string(afterInit), customInit)
	}
}

func TestRexConfigCheckBorderSquirrelLua(t *testing.T) {
	if _, err := exec.LookPath("rex"); err != nil {
		t.Skip("rex binary not in PATH; skipping live rex config check")
	}

	cases := []struct {
		name    string
		initLua string
	}{
		{
			name: "default_leader_bordersquirrel",
			initLua: `local bsq = require("bordersquirrel")
bsq.set_resume_dir("~/Code")
`,
		},
		{
			name: "custom_leader_override",
			initLua: `local bsq = require("bordersquirrel")
bsq.set_resume_dir("~/Code")
bsq.set_leader("ctrl+cmd+d")
`,
		},
		{
			name: "legacy_flightdeck_compat_shim",
			initLua: `local fd = require("flightdeck")
fd.set_resume_dir("~/Code")
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			xdg := t.TempDir()
			if _, err := InstallRexLuaModule(t.TempDir(), xdg); err != nil {
				t.Fatalf("InstallRexLuaModule: %v", err)
			}

			initPath := filepath.Join(xdg, "rex", "init.lua")
			if err := os.WriteFile(initPath, []byte(tc.initLua), 0o644); err != nil {
				t.Fatal(err)
			}

			cmd := exec.Command("rex", "config", "check", initPath, "--json")
			cmd.Env = append(os.Environ(), "XDG_CONFIG_HOME="+xdg)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("rex config check failed: %v\noutput:\n%s", err, string(out))
			}

			var report struct {
				Exists             bool              `json:"exists"`
				Bindings           int               `json:"bindings"`
				Modes              int               `json:"modes"`
				Actions            []json.RawMessage `json:"actions"`
				ResumeRulesOmitted []json.RawMessage `json:"resume_rules_omitted"`
				Diagnostics        []json.RawMessage `json:"diagnostics"`
			}
			if err := json.Unmarshal(out, &report); err != nil {
				t.Fatalf("parse rex config check JSON: %v\noutput:\n%s", err, string(out))
			}
			if !report.Exists {
				t.Fatal("expected exists=true")
			}
			if len(report.Actions) != 32 {
				t.Errorf("expected 32 actions (16 canonical + 16 legacy aliases), got %d", len(report.Actions))
			}
			if report.Modes != 2 {
				t.Errorf("expected 2 modes (bordersquirrel + flightdeck), got %d", report.Modes)
			}
			if report.Bindings != 35 {
				t.Errorf("expected 35 bindings, got %d", report.Bindings)
			}
			if len(report.ResumeRulesOmitted) != 0 {
				t.Errorf("expected 0 omitted resume rules, got %v", report.ResumeRulesOmitted)
			}
			if len(report.Diagnostics) != 0 {
				t.Errorf("expected 0 diagnostics, got %s", string(out))
			}
		})
	}
}

func TestRexLuaModuleRemoteServerRouting(t *testing.T) {
	for _, needle := range []string{
		`resolve_remote_host`,
		`view.server`,
		`view.host`,
		`ctx.server`,
		`ctx.host`,
		`os.getenv("REX_SERVER")`,
		`build_rex_cmd`,
		`"rex", "-S", remote_host`,
		`"--host"`,
		`discover_repos(scan_root, remote_host`,
		`launch_workspace(true, ctx)`,
	} {
		if !strings.Contains(RexLuaModule, needle) {
			t.Errorf("RexLuaModule missing remote routing construct %s", needle)
		}
	}

	// Ensure clip_last_response passes --host when remote_host is set.
	clipLastIdx := strings.Index(RexLuaModule, `name = "bordersquirrel_clip_last_response"`)
	resetIdx := strings.Index(RexLuaModule, `name = "bordersquirrel_reset_orchestrator"`)
	if clipLastIdx < 0 || resetIdx <= clipLastIdx {
		t.Fatal("failed to locate bordersquirrel_clip_last_response / bordersquirrel_reset_orchestrator blocks")
	}
	clipLastBlock := RexLuaModule[clipLastIdx:resetIdx]
	if !strings.Contains(clipLastBlock, `resolve_remote_host(view, ctx)`) || !strings.Contains(clipLastBlock, `"--host"`) {
		t.Errorf("bordersquirrel_clip_last_response must resolve remote host and pass --host:\n%s", clipLastBlock)
	}

	// Ensure reset_orchestrator routes through build_rex_cmd when remote.
	shortcutsIdx := strings.Index(RexLuaModule, `local shortcuts = {`)
	if shortcutsIdx <= resetIdx {
		t.Fatal("failed to locate shortcuts table after bordersquirrel_reset_orchestrator")
	}
	resetBlock := RexLuaModule[resetIdx:shortcutsIdx]
	if !strings.Contains(resetBlock, `resolve_remote_host(view, ctx)`) || !strings.Contains(resetBlock, `build_rex_cmd(remote_host, session_label, inner_cmd)`) {
		t.Errorf("bordersquirrel_reset_orchestrator must route through build_rex_cmd when attached remotely:\n%s", resetBlock)
	}

	// Ensure launch_workspace does not expand_tilde locally when remote_host is set.
	launchIdx := strings.Index(RexLuaModule, `local function launch_workspace(`)
	handlersIdx := strings.Index(RexLuaModule, `local action_handlers = {}`)
	if launchIdx < 0 || handlersIdx <= launchIdx {
		t.Fatal("failed to locate launch_workspace function")
	}
	launchBlock := RexLuaModule[launchIdx:handlersIdx]
	if !strings.Contains(launchBlock, `if not remote_host then`) || !strings.Contains(launchBlock, `build_rex_cmd(remote_host, session_label, inner_cmd)`) {
		t.Errorf("launch_workspace must guard expand_tilde and route via build_rex_cmd when remote:\n%s", launchBlock)
	}
}
