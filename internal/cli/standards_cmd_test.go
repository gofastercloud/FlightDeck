package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/standards"
)

func TestStandardsHelpExitsZero(t *testing.T) {
	cases := [][]string{
		{"standards", "-h"},
		{"standards", "--help"},
		{"standards", "help"},
		{"standards", "init", "-h"},
		{"standards", "init", "--help"},
		{"standards", "analyze", "-h"},
		{"standards", "analyze", "--help"},
		{"standards", "show", "-h"},
		{"standards", "show", "--help"},
	}
	for _, argv := range cases {
		var out, errBuf bytes.Buffer
		code := runStandardsCmd(argv[1:], &out, &errBuf)
		if code != 0 {
			t.Fatalf("%v exited %d (stderr: %s)", argv, code, errBuf.String())
		}
	}
}

func TestStandardsAnalyzeInitShowCLI(t *testing.T) {
	workdir := t.TempDir()
	orgDir := t.TempDir()

	if err := os.MkdirAll(filepath.Join(workdir, ".bsq"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workdir, ".bsq", "standards.md"), []byte("Repo coding invariant"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orgDir, "standards.md"), []byte("Org coding invariant"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. analyze --json (dry-run declarative instruction)
	var out, errBuf bytes.Buffer
	code := runStandardsCmd([]string{"analyze", "--workdir", workdir, "--json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("analyze failed (%d): %s", code, errBuf.String())
	}
	var analyzePlan standardsInitPlan
	if err := json.Unmarshal(out.Bytes(), &analyzePlan); err != nil {
		t.Fatalf("decode analyze json: %v", err)
	}
	if analyzePlan.Mode != "auto" || analyzePlan.DispatchedTo != "" || !strings.Contains(analyzePlan.Instruction, "standards-init") {
		t.Fatalf("unexpected analyze plan: %+v", analyzePlan)
	}

	// 2. init --dry-run (never dispatches)
	out.Reset()
	errBuf.Reset()
	dispatched := false
	code = runStandardsInstructionCmd(
		"init",
		false,
		[]string{"--workdir", workdir, "--mode", "code", "--force", "--session", "demo", "--dry-run"},
		&out,
		&errBuf,
		func(session, instruction string) error {
			dispatched = true
			return nil
		},
	)
	if code != 0 {
		t.Fatalf("init --dry-run failed (%d): %s", code, errBuf.String())
	}
	if dispatched {
		t.Fatal("init --dry-run must not dispatch")
	}
	if !strings.Contains(out.String(), "# Standards Init (code)") {
		t.Fatalf("expected rendered instruction, got:\n%s", out.String())
	}

	// 3. init --session --json (dispatches to session)
	out.Reset()
	errBuf.Reset()
	var gotSession, gotInstruction string
	code = runStandardsInstructionCmd(
		"init",
		false,
		[]string{"--workdir", workdir, "--mode", "publishing", "--force", "--session", "demo-sess", "--json"},
		&out,
		&errBuf,
		func(session, instruction string) error {
			gotSession = session
			gotInstruction = instruction
			return nil
		},
	)
	if code != 0 {
		t.Fatalf("init --session failed (%d): %s", code, errBuf.String())
	}
	if gotSession != "demo-sess" || !strings.Contains(gotInstruction, "standards-init") {
		t.Fatalf("unexpected dispatch args: session=%q", gotSession)
	}
	var initPlan standardsInitPlan
	if err := json.Unmarshal(out.Bytes(), &initPlan); err != nil {
		t.Fatalf("decode init json: %v", err)
	}
	if initPlan.DispatchedTo != "demo-sess" || !initPlan.Force || initPlan.Mode != "publishing" {
		t.Fatalf("unexpected init plan: %+v", initPlan)
	}

	// 4. show --org-pack --json
	out.Reset()
	errBuf.Reset()
	code = runStandardsCmd([]string{"show", "--mode", "code", "--workdir", workdir, "--org-pack", orgDir, "--json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("show failed (%d): %s", code, errBuf.String())
	}
	var resolved standards.Resolved
	if err := json.Unmarshal(out.Bytes(), &resolved); err != nil {
		t.Fatalf("decode show json: %v", err)
	}
	if len(resolved.Layers) < 2 || resolved.Layers[0].Tier != standards.TierOrg || resolved.Layers[1].Tier != standards.TierRepo {
		t.Fatalf("expected org > repo layers, got %+v", resolved.Layers)
	}
}
