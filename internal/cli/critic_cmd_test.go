package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/gate"
	"github.com/gofastercloud/bordersquirrel/internal/ledger"
)

func TestRunCriticCmdRecordPassWithBounces(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer

	code := runCriticCmd([]string{
		"record",
		"--pr", "42",
		"--verdict", "PASS",
		"--bounces", "2",
		"--summary", "Fixed after 2 rounds",
		"--model", "gemini-4-neon-high",
		"--workdir", dir,
		"--json",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit 0, got %d (stderr=%s)", code, stderr.String())
	}

	var res gate.RecordCriticVerdictResult
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		t.Fatalf("decode json output: %v (raw=%s)", err, stdout.String())
	}
	if res.TaskID != "pr-42" || res.Verdict.Verdict != gate.VerdictPass || res.Verdict.Attempt != 3 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(res.Recorded) != 3 || len(res.VerdictPaths) != 3 {
		t.Fatalf("expected 3 recorded receipts (2 FAIL + 1 PASS), got %d", len(res.Recorded))
	}
	for _, p := range res.VerdictPaths {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected verdict file %s to exist: %v", p, err)
		}
	}

	store, _, err := ledger.Open(ledger.Options{Dir: filepath.Join(dir, ".bsq")})
	if err != nil {
		t.Fatalf("open ledger: %v", err)
	}
	defer store.Close()
	events, _, err := store.ReadAll()
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	verdictEvents := 0
	for _, ev := range events {
		if ev.Type == ledger.EventCriticVerdict {
			verdictEvents++
		}
	}
	if verdictEvents != 3 {
		t.Fatalf("expected 3 CRITIC_VERDICT ledger events, got %d", verdictEvents)
	}
}

func TestRunCriticCmdValidationErrors(t *testing.T) {
	var stdout, stderr bytes.Buffer

	if code := runCriticCmd([]string{}, &stdout, &stderr); code != 2 {
		t.Fatalf("expected exit 2 on empty args, got %d", code)
	}
	if code := runCriticCmd([]string{"unknown"}, &stdout, &stderr); code != 2 {
		t.Fatalf("expected exit 2 on unknown subcommand, got %d", code)
	}
	if code := runCriticCmd([]string{"record", "--verdict", "PASS"}, &stdout, &stderr); code != 2 {
		t.Fatalf("expected exit 2 when neither --pr nor --task-id is set, got %d", code)
	}
	if code := runCriticCmd([]string{"record", "--pr", "1", "--verdict", "MAYBE"}, &stdout, &stderr); code != 2 {
		t.Fatalf("expected exit 2 on invalid verdict, got %d", code)
	}
	if !strings.Contains(stderr.String(), "PASS or FAIL") {
		t.Fatalf("expected PASS or FAIL hint in stderr, got %s", stderr.String())
	}
}
