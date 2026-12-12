package cli

import (
	"bytes"
	"encoding/json"
	"github.com/gofastercloud/bordersquirrel/internal/session"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/gate"
	"github.com/gofastercloud/bordersquirrel/internal/ledger"
	"github.com/gofastercloud/bordersquirrel/internal/policy"
)

func initTestGitRepo(t *testing.T, dir string) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	gitEnv := append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = gitEnv
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	run("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	run("add", "README.md")
	run("commit", "-m", "init")
	run("checkout", "-b", "feat/test-pr")
	if err := os.WriteFile(filepath.Join(dir, "feature.txt"), []byte("feat\n"), 0o644); err != nil {
		t.Fatalf("write feature: %v", err)
	}
	run("add", "feature.txt")
	run("commit", "-m", "feat")
	revCmd := exec.Command("git", "-C", dir, "rev-parse", "HEAD")
	revCmd.Env = gitEnv
	shaOut, err := revCmd.Output()
	if err != nil {
		t.Fatalf("rev-parse: %v", err)
	}
	run("checkout", "main")
	return strings.TrimSpace(string(shaOut))
}

func TestRunMQCmd_Lifecycle(t *testing.T) {
	dir := t.TempDir()
	headSHA := initTestGitRepo(t, dir)

	contractPath := filepath.Join(dir, "contract.json")
	contract := gate.AcceptanceContract{
		SchemaVersion:  gate.ContractSchemaVersion,
		TaskID:         "task-42",
		BaseRef:        "main",
		Goal:           "test contract",
		OwnedPaths:     []string{"feature.txt"},
		RequiredChecks: []string{"true"},
		BehavioralAssertions: []gate.BehavioralAssertion{
			{ID: "A1", Description: "d", VerificationHint: "h"},
		},
	}
	rawContract, err := json.Marshal(contract)
	if err != nil {
		t.Fatalf("marshal contract: %v", err)
	}
	if err := os.WriteFile(contractPath, rawContract, 0o644); err != nil {
		t.Fatalf("write contract: %v", err)
	}

	var stdout, stderr bytes.Buffer
	code := runMQCmd([]string{
		"enqueue",
		"--workdir", dir,
		"--pr", "42",
		"--branch", "feat/test-pr",
		"--head-sha", headSHA,
		"--contract", contractPath,
		"--priority", "1",
		"--builder", "b1",
		"--needs-human-approval",
		"--skip-critic-check",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("mq enqueue exit=%d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Enqueued PR #42") {
		t.Fatalf("unexpected enqueue stdout: %s", stdout.String())
	}

	// Status --json
	stdout.Reset()
	stderr.Reset()
	code = runMQCmd([]string{"status", "--workdir", dir, "--json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("mq status --json exit=%d stderr=%s", code, stderr.String())
	}
	var store gate.MQStore
	if err := json.Unmarshal(stdout.Bytes(), &store); err != nil {
		t.Fatalf("unmarshal mq status: %v", err)
	}
	if len(store.Items) != 1 || store.Items[0].PRNumber != 42 || store.Items[0].TaskID != "task-42" || !store.Items[0].NeedsHumanAppr {
		t.Fatalf("unexpected mq store: %+v", store)
	}

	// Pause
	stdout.Reset()
	stderr.Reset()
	if code := runMQCmd([]string{"pause", "--workdir", dir}, &stdout, &stderr); code != 0 {
		t.Fatalf("mq pause exit=%d stderr=%s", code, stderr.String())
	}

	// Run --once while paused
	stdout.Reset()
	stderr.Reset()
	if code := runMQCmd([]string{"run", "--once", "--workdir", dir}, &stdout, &stderr); code != 0 {
		t.Fatalf("mq run --once exit=%d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "paused=true") {
		t.Fatalf("expected paused=true in run output, got: %s", stdout.String())
	}

	// Resume
	stdout.Reset()
	stderr.Reset()
	if code := runMQCmd([]string{"resume", "--workdir", dir}, &stdout, &stderr); code != 0 {
		t.Fatalf("mq resume exit=%d stderr=%s", code, stderr.String())
	}

	// Eject
	stdout.Reset()
	stderr.Reset()
	if code := runMQCmd([]string{"eject", "--workdir", dir, "--pr", "42", "--reason", "conflict", "--conflict", "a.go,b.go"}, &stdout, &stderr); code != 0 {
		t.Fatalf("mq eject exit=%d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Ejected PR #42") {
		t.Fatalf("unexpected eject stdout: %s", stdout.String())
	}

	// Error cases
	if code := runMQCmd(nil, &stdout, &stderr); code != 2 {
		t.Fatalf("expected exit 2 on empty args, got %d", code)
	}
	if code := runMQCmd([]string{"unknown"}, &stdout, &stderr); code != 2 {
		t.Fatalf("expected exit 2 on unknown subcommand, got %d", code)
	}
	if code := runMQCmd([]string{"enqueue", "--pr", "0"}, &stdout, &stderr); code != 2 {
		t.Fatalf("expected exit 2 on --pr 0, got %d", code)
	}
	if code := runMQCmd([]string{"eject", "--pr", "42"}, &stdout, &stderr); code != 2 {
		t.Fatalf("expected exit 2 on missing --reason, got %d", code)
	}
}

func TestRunLedgerCmd_TailSnapshotCompactReplay(t *testing.T) {
	dir := t.TempDir()
	ledgerDir := filepath.Join(dir, ".bsq")
	store, _, err := ledger.Open(ledger.Options{Dir: ledgerDir})
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	for i := 0; i < 3; i++ {
		if _, err := store.Append(ledger.Envelope{
			Type:    ledger.EventWaveDispatched,
			Session: "FD-Test",
			TaskID:  "t1",
			Payload: json.RawMessage(`{"wave":"w1"}`),
		}); err != nil {
			t.Fatalf("Append %d: %v", i, err)
		}
	}
	_ = store.Close()

	var stdout, stderr bytes.Buffer
	code := runLedgerCmd([]string{"tail", "--workdir", dir, "--since-seq", "1", "--limit", "2", "--json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("ledger tail exit=%d stderr=%s", code, stderr.String())
	}
	var tailRes ledger.TailResult
	if err := json.Unmarshal(stdout.Bytes(), &tailRes); err != nil {
		t.Fatalf("unmarshal tail: %v", err)
	}
	if len(tailRes.Events) != 2 || tailRes.Events[0].Seq != 2 || tailRes.Events[1].Seq != 3 {
		t.Fatalf("unexpected tail events: %+v", tailRes)
	}

	stdout.Reset()
	stderr.Reset()
	if code := runLedgerCmd([]string{"snapshot", "--workdir", dir, "--json"}, &stdout, &stderr); code != 0 {
		t.Fatalf("ledger snapshot exit=%d stderr=%s", code, stderr.String())
	}
	var snap ledger.SnapshotState
	if err := json.Unmarshal(stdout.Bytes(), &snap); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if snap.SchemaVersion != ledger.CurrentSchemaVersion {
		t.Fatalf("expected SchemaVersion=%d, got %d", ledger.CurrentSchemaVersion, snap.SchemaVersion)
	}

	stdout.Reset()
	stderr.Reset()
	if code := runLedgerCmd([]string{"compact", "--workdir", dir, "--json"}, &stdout, &stderr); code != 0 {
		t.Fatalf("ledger compact exit=%d stderr=%s", code, stderr.String())
	}
	var compacted ledger.SnapshotState
	if err := json.Unmarshal(stdout.Bytes(), &compacted); err != nil {
		t.Fatalf("unmarshal compact: %v", err)
	}
	if compacted.LastSeq < 3 {
		t.Fatalf("expected compacted LastSeq >= 3, got %d", compacted.LastSeq)
	}

	stdout.Reset()
	stderr.Reset()
	if code := runLedgerCmd([]string{"snapshot", "--workdir", dir, "--json"}, &stdout, &stderr); code != 0 {
		t.Fatalf("ledger snapshot after compact exit=%d stderr=%s", code, stderr.String())
	}
	if err := json.Unmarshal(stdout.Bytes(), &snap); err != nil {
		t.Fatalf("unmarshal snapshot after compact: %v", err)
	}
	if snap.LastSeq < 3 {
		t.Fatalf("expected LastSeq >= 3 after compact, got %d", snap.LastSeq)
	}

	stdout.Reset()
	stderr.Reset()
	if code := runLedgerCmd([]string{"replay", "--workdir", dir, "--json"}, &stdout, &stderr); code != 0 {
		t.Fatalf("ledger replay exit=%d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"snapshot"`) {
		t.Fatalf("expected snapshot key in replay JSON: %s", stdout.String())
	}

	if code := runLedgerCmd([]string{"bogus"}, &stdout, &stderr); code != 2 {
		t.Fatalf("expected exit 2 on unknown ledger subcommand, got %d", code)
	}
}

func TestRunGrantCmd_LifecycleAndTamperRejection(t *testing.T) {
	dir := t.TempDir()
	initTestGitRepo(t, dir)
	keyPath := filepath.Join(t.TempDir(), "grant.key")

	var stdout, stderr bytes.Buffer
	if code := runGrantCmd([]string{"init-key", "--key", keyPath, "--workdir", dir}, &stdout, &stderr); code != 0 {
		t.Fatalf("grant init-key exit=%d stderr=%s", code, stderr.String())
	}
	if _, err := os.Stat(keyPath); err != nil {
		t.Fatalf("expected key file at %s: %v", keyPath, err)
	}

	stdout.Reset()
	stderr.Reset()
	if code := runGrantCmd([]string{
		"issue",
		"--worktree", dir,
		"--role", "builder",
		"--task", "task-99",
		"--agent", "builder-1",
		"--allow", "cmd/**,README.md",
		"--deny", "secrets/**",
		"--ttl", "1h",
		"--key", keyPath,
	}, &stdout, &stderr); code != 0 {
		t.Fatalf("grant issue exit=%d stderr=%s", code, stderr.String())
	}

	// Show
	stdout.Reset()
	stderr.Reset()
	if code := runGrantCmd([]string{"show", "--worktree", dir, "--json"}, &stdout, &stderr); code != 0 {
		t.Fatalf("grant show exit=%d stderr=%s", code, stderr.String())
	}
	var shown policy.WorktreeGrant
	if err := json.Unmarshal(stdout.Bytes(), &shown); err != nil {
		t.Fatalf("unmarshal grant show: %v", err)
	}
	if shown.TaskID != "task-99" || shown.Role != "builder" {
		t.Fatalf("unexpected grant shown: %+v", shown)
	}

	// Verify valid
	stdout.Reset()
	stderr.Reset()
	if code := runGrantCmd([]string{"verify", "--worktree", dir, "--key", keyPath, "--json"}, &stdout, &stderr); code != 0 {
		t.Fatalf("grant verify exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), `"valid": true`) {
		t.Fatalf("expected valid:true in verify output: %s", stdout.String())
	}

	// Tamper with grant file and confirm verify fails closed (exit 1)
	grantFile := filepath.Join(dir, policy.WorktreeGrantRelPath)
	_ = os.Chmod(grantFile, 0o644)
	shown.Role = "cto"
	tampered, _ := json.MarshalIndent(shown, "", "  ")
	if err := os.WriteFile(grantFile, tampered, 0o444); err != nil {
		t.Fatalf("write tampered grant: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := runGrantCmd([]string{"verify", "--worktree", dir, "--key", keyPath, "--json"}, &stdout, &stderr); code != 1 {
		t.Fatalf("expected exit 1 on tampered grant, got %d", code)
	}
	if !strings.Contains(stdout.String(), `"valid": false`) {
		t.Fatalf("expected valid:false on tampered grant, got: %s", stdout.String())
	}

	// Expired grant rejection
	stdout.Reset()
	stderr.Reset()
	if code := runGrantCmd([]string{
		"issue",
		"--worktree", dir,
		"--role", "builder",
		"--task", "task-exp",
		"--agent", "builder-1",
		"--ttl", "1ms",
		"--key", keyPath,
	}, &stdout, &stderr); code != 0 {
		t.Fatalf("grant issue short ttl exit=%d stderr=%s", code, stderr.String())
	}
	time.Sleep(10 * time.Millisecond)
	stdout.Reset()
	stderr.Reset()
	if code := runGrantCmd([]string{"verify", "--worktree", dir, "--key", keyPath}, &stdout, &stderr); code != 1 {
		t.Fatalf("expected exit 1 on expired grant, got %d", code)
	}

	// Error cases
	if code := runGrantCmd([]string{"issue", "--worktree", dir, "--role", "invalid", "--task", "t", "--agent", "a"}, &stdout, &stderr); code != 2 {
		t.Fatalf("expected exit 2 on invalid role, got %d", code)
	}
}

type fakeRemoteDoctorRunner struct {
	gotHost    string
	gotTimeout time.Duration
	probe      session.RemoteHostProbe
}

func (f *fakeRemoteDoctorRunner) ProbeHost(host string, timeout time.Duration) (session.RemoteHostProbe, error) {
	f.gotHost = host
	f.gotTimeout = timeout
	return f.probe, nil
}

func TestRunDoctorCmd_RemoteWiring(t *testing.T) {
	nowNano := time.Now().UnixNano()
	runner := &fakeRemoteDoctorRunner{
		probe: session.RemoteHostProbe{
			RexVersion:     "1.0.1",
			RexAPIRecv:     31,
			OS:             "linux",
			Arch:           "arm64",
			NProc:          4,
			MemAvailMiB:    4096,
			GitVersion:     "2.47.3",
			GoVersion:      "go1.24.4",
			GHVersion:      "2.46.0",
			GHAuthed:       true,
			AgentBin:       "/home/pi/.local/bin/agy",
			FlightDeckBin:  "/home/pi/.local/bin/flightdeck",
			RemoteUnixNano: nowNano,
			LocalUnixNano:  nowNano,
			RaceSupported:  false,
			MaxOpenFiles:   65536,
			FSAvailable:    true,
		},
	}

	var stdout, stderr bytes.Buffer
	code := runDoctorCmd([]string{
		"--remote", "hobby-pi",
		"--timeout", "7s",
		"--clock-skew-tolerance", "2s",
	}, &stdout, &stderr, runner)
	if code != 0 {
		t.Fatalf("doctor --remote exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	if runner.gotHost != "hobby-pi" || runner.gotTimeout != 7*time.Second {
		t.Fatalf("unexpected runner args: host=%q timeout=%v", runner.gotHost, runner.gotTimeout)
	}
	if !strings.Contains(stdout.String(), "rex-reachability") {
		t.Fatalf("expected rex-reachability in doctor output: %s", stdout.String())
	}
}

func TestRunRetroCmd_JSONL(t *testing.T) {
	brainDir := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := runRetroCmd([]string{"--brain", brainDir, "--all", "--jsonl"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("retro --jsonl exit=%d stderr=%s", code, stderr.String())
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected 1 summary JSONL line, got %d: %q", len(lines), stdout.String())
	}
	if !strings.Contains(lines[0], `"type":"summary"`) {
		t.Fatalf("expected summary record, got: %s", lines[0])
	}

	if code := runRetroCmd([]string{"--json", "--jsonl"}, &stdout, &stderr); code != 2 {
		t.Fatalf("expected exit 2 for --json + --jsonl, got %d", code)
	}
}

func TestRunFleetBoardCmd_IngestJSON(t *testing.T) {
	stateHome := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateHome)

	msg := bsq.FleetBoardMessage{
		Project: "testproj",
		From:    "BS-PM-testproj",
		To:      "BS-App",
		Text:    "[dispatch] run tests",
		MsgID:   "msg-cli-1",
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("marshal msg: %v", err)
	}

	var stdout, stderr bytes.Buffer
	code := runFleetBoardCmd([]string{"--project", "testproj", "--ingest-json", "-"}, bytes.NewReader(raw), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("fleet board --ingest-json - exit=%d stderr=%s", code, stderr.String())
	}
	var ack bsq.FleetBoardAck
	if err := json.Unmarshal(stdout.Bytes(), &ack); err != nil {
		t.Fatalf("unmarshal ack: %v (raw=%q)", err, stdout.String())
	}
	if ack.AckedSeq != 1 || ack.MsgID != "msg-cli-1" {
		t.Fatalf("unexpected ack: %+v", ack)
	}

	// File path mode
	msgFile := filepath.Join(t.TempDir(), "msg.json")
	msg.MsgID = "msg-cli-2"
	raw2, _ := json.Marshal(msg)
	if err := os.WriteFile(msgFile, raw2, 0o644); err != nil {
		t.Fatalf("write msgFile: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	code = runFleetBoardCmd([]string{"--project", "testproj", "--ingest-json", msgFile}, nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("fleet board --ingest-json file exit=%d stderr=%s", code, stderr.String())
	}
	var ack2 bsq.FleetBoardAck
	if err := json.Unmarshal(stdout.Bytes(), &ack2); err != nil {
		t.Fatalf("unmarshal ack2: %v", err)
	}
	if ack2.AckedSeq != 2 || ack2.MsgID != "msg-cli-2" {
		t.Fatalf("unexpected ack2: %+v", ack2)
	}
}
