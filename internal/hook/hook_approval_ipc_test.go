package hook

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/ledger"
	"github.com/gofastercloud/bordersquirrel/internal/policy"
)

func TestPreToolUseHook_DirectApprovalIPC(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	ledgerStore, _, err := ledger.Open(ledger.Options{
		Dir:   filepath.Join(tmp, "ledger"),
		Fsync: ledger.FsyncNever,
	})
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	defer func() { _ = ledgerStore.Close() }()

	ipcStore, err := policy.NewApprovalIPCStore(filepath.Join(tmp, "approvals"), ledgerStore)
	if err != nil {
		t.Fatalf("NewApprovalIPCStore: %v", err)
	}
	defer func() { _ = ipcStore.Close() }()

	// Resolve the pending approval asynchronously via IPC without touching any Rex PTY.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			pending, listErr := ipcStore.ListPending()
			if listErr == nil && len(pending) == 1 {
				_, _ = ipcStore.ResolveApproval(pending[0].ID, "approve", "operator", "approved via ipc")
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()

	var out bytes.Buffer
	env := func(k string) string {
		switch k {
		case "BSQ_SESSION":
			return "FD-hook-ipc"
		case "BSQ_ROLE":
			return "builder"
		case "BSQ_STRICT_POLICY":
			return "1"
		default:
			return ""
		}
	}

	p := hookPayload{
		HookEventName: "PreToolUse",
		ToolName:      "Write",
		ToolUseID:     "tu-123",
		ToolInput:     map[string]any{"file_path": filepath.Join(tmp, "outside.go")},
		Cwd:           tmp,
	}

	runPreToolUseHookWithDeps(p, &out, env, hookDeps{
		workdir:         tmp,
		approvalIPC:     ipcStore,
		approvalTimeout: 2 * time.Second,
	})
	wg.Wait()

	// Claude Code PreToolUse allow signal is empty stdout (not a deny JSON).
	if bytes.Contains(out.Bytes(), []byte("deny")) {
		t.Fatalf("expected hook to allow after IPC approval, got %s", out.String())
	}

	state, _, _, err := ledgerStore.Replay()
	if err != nil {
		t.Fatalf("ledger.Replay: %v", err)
	}
	if len(state.ResolvedApprovals) != 1 {
		t.Fatalf("expected 1 resolved approval in ledger, got %d", len(state.ResolvedApprovals))
	}
}

func TestPreToolUseHook_DirectApprovalIPCDenied(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	ipcStore, err := policy.NewApprovalIPCStore(filepath.Join(tmp, "approvals"), nil)
	if err != nil {
		t.Fatalf("NewApprovalIPCStore: %v", err)
	}
	defer func() { _ = ipcStore.Close() }()

	go func() {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			pending, listErr := ipcStore.ListPending()
			if listErr == nil && len(pending) == 1 {
				_, _ = ipcStore.ResolveApproval(pending[0].ID, "deny", "operator", "blocked by policy")
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()

	var out bytes.Buffer
	env := func(k string) string {
		switch k {
		case "BSQ_SESSION":
			return "FD-hook-deny"
		case "BSQ_ROLE":
			return "builder"
		case "BSQ_STRICT_POLICY":
			return "1"
		default:
			return ""
		}
	}
	p := hookPayload{
		HookEventName: "PreToolUse",
		ToolName:      "Write",
		ToolUseID:     "tu-deny",
		ToolInput:     map[string]any{"file_path": filepath.Join(tmp, "outside.go")},
		Cwd:           tmp,
	}

	runPreToolUseHookWithDeps(p, &out, env, hookDeps{
		workdir:         tmp,
		approvalIPC:     ipcStore,
		approvalTimeout: 2 * time.Second,
	})

	var resp map[string]any
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatalf("expected JSON deny output, got %q (%v)", out.String(), err)
	}
}
