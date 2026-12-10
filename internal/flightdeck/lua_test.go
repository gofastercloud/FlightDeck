package flightdeck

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

	if !strings.Contains(RexLuaModule, `rex.set("resume.trust.flightdeck"`) {
		t.Fatal("RexLuaModule missing resume.trust.flightdeck registration")
	}

	// Ensure all flags from rexosc.FlightDeckResumeTrustLua are present in flightdeck.lua.
	flagRe := regexp.MustCompile(`\["(--[a-z0-9-]+)"\]`)
	for _, m := range flagRe.FindAllStringSubmatch(rexosc.FlightDeckResumeTrustLua, -1) {
		flag := m[1]
		if !strings.Contains(RexLuaModule, `["`+flag+`"]`) {
			t.Errorf("RexLuaModule missing resume trust flag %q from FlightDeckResumeTrustLua", flag)
		}
	}

	expectedActions := []string{
		"flightdeck_escalations",
		"flightdeck_workspaces",
		"flightdeck_launch_yolo",
		"flightdeck_refresh_tests",
		"flightdeck_refresh_prs",
		"flightdeck_refresh_issues",
		"flightdeck_refresh_all",
		"flightdeck_review_toggle",
		"flightdeck_review_close",
		"flightdeck_rotate_cto",
		"flightdeck_clip_drawer",
		"flightdeck_clip_last_response",
		"flightdeck_fleet_board",
		"flightdeck_reset_orchestrator",
		"flightdeck_promote_project",
		"flightdeck_shortcuts",
	}
	for _, action := range expectedActions {
		if !strings.Contains(RexLuaModule, `name = "`+action+`"`) {
			t.Errorf("RexLuaModule missing action %q", action)
		}
	}

	for _, needle := range []string{
		`["--project"]`,
		`["--yolo"]`,
		`"--yolo"`,
		`"__new_yolo__"`,
		`rex.bind("flightdeck/y", "flightdeck_launch_yolo")`,
		`rex.bind("flightdeck/s", "flightdeck_clip_drawer")`,
		`rex.bind("flightdeck/l", "flightdeck_clip_last_response")`,
		`rex.bind("flightdeck/b", "flightdeck_fleet_board")`,
		`rex.bind("flightdeck/i", "flightdeck_refresh_issues")`,
		`rex.bind("flightdeck/o", "flightdeck_reset_orchestrator")`,
		`rex.bind("flightdeck/h", "flightdeck_shortcuts")`,
		`title = "FlightDeck: Keyboard Shortcuts…"`,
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
		`"FlightDeck Launch Failed"`,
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

	if !strings.Contains(RexLuaModule, `rex.mode("flightdeck", { exclusive = true })`) {
		t.Error(`RexLuaModule missing rex.mode("flightdeck", { exclusive = true })`)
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

	// Case 1: init.lua absent — InstallRexLuaModule must not create it.
	dst, err := InstallRexLuaModule(home, xdg)
	if err != nil {
		t.Fatalf("InstallRexLuaModule failed: %v", err)
	}
	wantDst := filepath.Join(xdg, "rex", "flightdeck.lua")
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

func TestRexConfigCheckFlightDeckLua(t *testing.T) {
	if _, err := exec.LookPath("rex"); err != nil {
		t.Skip("rex binary not in PATH; skipping live rex config check")
	}

	cases := []struct {
		name    string
		initLua string
	}{
		{
			name: "default_leader",
			initLua: `local fd = require("flightdeck")
fd.set_resume_dir("~/Code")
`,
		},
		{
			name: "custom_leader_override",
			initLua: `local fd = require("flightdeck")
fd.set_resume_dir("~/Code")
fd.set_leader("ctrl+cmd+d")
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
			if len(report.Actions) != 16 {
				t.Errorf("expected 16 actions, got %d", len(report.Actions))
			}
			if report.Modes != 1 {
				t.Errorf("expected 1 mode, got %d", report.Modes)
			}
			if report.Bindings != 18 {
				t.Errorf("expected 18 bindings, got %d", report.Bindings)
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
	clipLastIdx := strings.Index(RexLuaModule, `name = "flightdeck_clip_last_response"`)
	resetIdx := strings.Index(RexLuaModule, `name = "flightdeck_reset_orchestrator"`)
	if clipLastIdx < 0 || resetIdx <= clipLastIdx {
		t.Fatal("failed to locate flightdeck_clip_last_response / flightdeck_reset_orchestrator blocks")
	}
	clipLastBlock := RexLuaModule[clipLastIdx:resetIdx]
	if !strings.Contains(clipLastBlock, `resolve_remote_host(view, ctx)`) || !strings.Contains(clipLastBlock, `"--host"`) {
		t.Errorf("flightdeck_clip_last_response must resolve remote host and pass --host:\n%s", clipLastBlock)
	}

	// Ensure reset_orchestrator routes through build_rex_cmd when remote.
	shortcutsIdx := strings.Index(RexLuaModule, `local shortcuts = {`)
	if shortcutsIdx <= resetIdx {
		t.Fatal("failed to locate shortcuts table after flightdeck_reset_orchestrator")
	}
	resetBlock := RexLuaModule[resetIdx:shortcutsIdx]
	if !strings.Contains(resetBlock, `resolve_remote_host(view, ctx)`) || !strings.Contains(resetBlock, `build_rex_cmd(remote_host, session_label, inner_cmd)`) {
		t.Errorf("flightdeck_reset_orchestrator must route through build_rex_cmd when attached remotely:\n%s", resetBlock)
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
