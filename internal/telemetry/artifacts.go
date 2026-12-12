package telemetry

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	// DefaultRollupTTL is the short freshness window for cached rollup and
	// git worktree discovery results.
	DefaultRollupTTL  = 60 * time.Second
	rollupCacheSubdir = "pr-rollups"
)

// TTLCacheFile wraps a cached payload with a fetch timestamp for TTL checks.
type TTLCacheFile[T any] struct {
	FetchedAt time.Time `json:"fetched_at"`
	Data      T         `json:"data"`
}

// LoadTTLJSON reads a TTLCacheFile[T] from path and returns its Data when
// present, valid, and younger than ttl relative to now.
func LoadTTLJSON[T any](path string, now time.Time, ttl time.Duration) (T, bool) {
	var zero T
	if strings.TrimSpace(path) == "" || ttl <= 0 {
		return zero, false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return zero, false
	}
	var wrapper TTLCacheFile[T]
	if json.Unmarshal(raw, &wrapper) != nil || wrapper.FetchedAt.IsZero() {
		return zero, false
	}
	if age := now.Sub(wrapper.FetchedAt); age < 0 || age >= ttl {
		return zero, false
	}
	return wrapper.Data, true
}

// SaveTTLJSON atomically writes v wrapped in a TTLCacheFile[T] to path with 0o600 mode.
func SaveTTLJSON[T any](path string, v T) error {
	return WriteCompactJSONAtomic(path, TTLCacheFile[T]{FetchedAt: time.Now().UTC(), Data: v}, 0o600)
}

// WorktreePathsCached discovers git worktree paths associated with workdir
// (excluding workdir itself), caching results in <cacheDir>/pr-rollups/wt-<sha256>.json.
func WorktreePathsCached(workdir, cacheDir string, ttl time.Duration) ([]string, error) {
	norm := NormaliseScopePath(workdir)
	if norm == "" {
		return nil, nil
	}
	var cachePath string
	if strings.TrimSpace(cacheDir) != "" && ttl > 0 {
		sum := sha256.Sum256([]byte("wt|" + norm))
		cachePath = filepath.Join(cacheDir, rollupCacheSubdir, "wt-"+hex.EncodeToString(sum[:])+".json")
		if cached, ok := LoadTTLJSON[[]string](cachePath, time.Now(), ttl); ok {
			return cached, nil
		}
	}
	paths, err := discoverGitWorktreePaths(workdir)
	if err != nil {
		return nil, err
	}
	if cachePath != "" {
		_ = SaveTTLJSON(cachePath, paths)
	}
	return paths, nil
}

func discoverGitWorktreePaths(workdir string) ([]string, error) {
	wd := strings.TrimSpace(workdir)
	if wd == "" {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "worktree", "list", "--porcelain").Output()
	if err != nil {
		return nil, err
	}
	seen := map[string]struct{}{NormaliseScopePath(wd): {}}
	var extra []string
	for _, line := range bytes.Split(out, []byte{'\n'}) {
		if s := strings.TrimSpace(string(line)); strings.HasPrefix(s, "worktree ") {
			wtPath := strings.TrimSpace(strings.TrimPrefix(s, "worktree "))
			if norm := NormaliseScopePath(wtPath); norm != "" {
				if _, ok := seen[norm]; !ok {
					seen[norm] = struct{}{}
					extra = append(extra, wtPath)
				}
			}
		}
	}
	return extra, nil
}

// VerdictReceipt represents a read-only Critic verdict receipt under .bsq/verdicts/*.json.
type VerdictReceipt struct {
	TaskID            string              `json:"task_id"`
	Verdict           string              `json:"verdict"`
	Attempt           int                 `json:"attempt"`
	DurationMs        int64               `json:"duration_ms"`
	CreatedAt         time.Time           `json:"created_at,omitempty"`
	AntiFalsification *VerdictAntiFalsify `json:"anti_falsification,omitempty"`
}

// VerdictAntiFalsify mirrors the anti_falsification summary in Critic receipts.
type VerdictAntiFalsify struct {
	StaticViolations    int    `json:"static_violations"`
	OwnershipViolations int    `json:"ownership_violations"`
	RevertCheckRan      bool   `json:"revert_check_ran"`
	RevertCheckPassed   bool   `json:"revert_check_passed"`
	RevertCheckOutcome  string `json:"revert_check_outcome"`
}

// LoadVerdictReceipts reads all valid JSON verdict receipts from <workdir>/.bsq/verdicts/.
func LoadVerdictReceipts(workdir string) ([]VerdictReceipt, error) {
	if strings.TrimSpace(workdir) == "" {
		return nil, nil
	}
	verdictsDir := filepath.Join(workdir, ".bsq", "verdicts")
	entries, err := os.ReadDir(verdictsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []VerdictReceipt
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(verdictsDir, e.Name()))
		if err != nil {
			continue
		}
		var vr VerdictReceipt
		if json.Unmarshal(raw, &vr) != nil {
			continue
		}
		vr.Verdict = strings.ToUpper(strings.TrimSpace(vr.Verdict))
		if vr.TaskID != "" && (vr.Verdict == "PASS" || vr.Verdict == "FAIL") {
			out = append(out, vr)
		}
	}
	return out, nil
}

// MQQueueItem mirrors one PR entry in <workdir>/.bsq/mq/queue.json.
type MQQueueItem struct {
	PRNumber    int    `json:"pr_number"`
	TaskID      string `json:"task_id,omitempty"`
	Branch      string `json:"branch,omitempty"`
	State       string `json:"state"`
	BatchID     string `json:"batch_id,omitempty"`
	EjectReason string `json:"eject_reason,omitempty"`
}

// MQQueueSnapshot mirrors <workdir>/.bsq/mq/queue.json.
type MQQueueSnapshot struct {
	BaseBranch    string        `json:"base_branch,omitempty"`
	Paused        bool          `json:"paused"`
	ActiveBatchID string        `json:"active_batch_id,omitempty"`
	Items         []MQQueueItem `json:"items,omitempty"`
}

// LoadMQQueue reads <workdir>/.bsq/mq/queue.json, returning (nil, nil) when absent.
func LoadMQQueue(workdir string) (*MQQueueSnapshot, error) {
	if strings.TrimSpace(workdir) == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(filepath.Join(workdir, ".bsq", "mq", "queue.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var snap MQQueueSnapshot
	return &snap, json.Unmarshal(raw, &snap)
}

// LSPEvent mirrors one line of <workdir>/.bsq/lsp-telemetry.jsonl.
type LSPEvent struct {
	Timestamp         time.Time `json:"ts"`
	Command           string    `json:"command"`
	Server            string    `json:"server,omitempty"`
	DurationMs        int64     `json:"duration_ms"`
	Hits              int       `json:"hits"`
	DaemonUsed        bool      `json:"daemon_used,omitempty"`
	EstToolCallsSaved int       `json:"est_tool_calls_saved"`
	EstTokensSaved    int       `json:"est_tokens_saved"`
}

// LSPSummary aggregates `bsq lsp` telemetry from <workdir>/.bsq/lsp-telemetry.jsonl.
type LSPSummary struct {
	TotalCalls        int            `json:"total_calls"`
	Hits              int            `json:"hits"`
	DaemonCalls       int            `json:"daemon_calls"`
	EstToolCallsSaved int            `json:"est_tool_calls_saved"`
	EstTokensSaved    int            `json:"est_tokens_saved"`
	AvgDurationMs     int64          `json:"avg_duration_ms"`
	ByCommand         map[string]int `json:"by_command,omitempty"`
	ByServer          map[string]int `json:"by_server,omitempty"`
}

// LoadLSPTelemetry reads and aggregates <workdir>/.bsq/lsp-telemetry.jsonl,
// returning an empty LSPSummary and nil error when the file does not exist.
func LoadLSPTelemetry(workdir string, since *time.Time) (LSPSummary, error) {
	if strings.TrimSpace(workdir) == "" {
		return LSPSummary{}, nil
	}
	f, err := os.Open(filepath.Join(workdir, ".bsq", "lsp-telemetry.jsonl"))
	if err != nil {
		if os.IsNotExist(err) {
			return LSPSummary{}, nil
		}
		return LSPSummary{}, err
	}
	defer f.Close()

	sum := LSPSummary{ByCommand: make(map[string]int), ByServer: make(map[string]int)}
	var totalDuration int64
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 16*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		var ev LSPEvent
		if line == "" || json.Unmarshal([]byte(line), &ev) != nil || !InWindow(ev.Timestamp, since) {
			continue
		}
		sum.TotalCalls++
		totalDuration += ev.DurationMs
		if ev.Hits > 0 {
			sum.Hits++
		}
		if ev.DaemonUsed {
			sum.DaemonCalls++
		}
		if ev.Command != "" {
			sum.ByCommand[ev.Command]++
		}
		if ev.Server != "" {
			sum.ByServer[ev.Server]++
		}
		sum.EstToolCallsSaved += ev.EstToolCallsSaved
		sum.EstTokensSaved += ev.EstTokensSaved
	}
	if sum.TotalCalls > 0 {
		sum.AvgDurationMs = totalDuration / int64(sum.TotalCalls)
	}
	return sum, scanner.Err()
}
