package lsp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const telemetryFileName = "lsp-telemetry.jsonl"

// TelemetryEvent records one `bsq lsp` invocation in `<root>/.bsq/lsp-telemetry.jsonl`.
type TelemetryEvent struct {
	Timestamp         time.Time `json:"ts"`
	Command           string    `json:"command"`
	Server            string    `json:"server,omitempty"`
	Root              string    `json:"root,omitempty"`
	DurationMs        int64     `json:"duration_ms"`
	Hits              int       `json:"hits"`
	Available         bool      `json:"available"`
	DaemonUsed        bool      `json:"daemon_used,omitempty"`
	Err               string    `json:"err,omitempty"`
	EstToolCallsSaved int       `json:"est_tool_calls_saved"`
	EstTokensSaved    int       `json:"est_tokens_saved"`
}

// TelemetrySummary aggregates LSP usage and estimated savings across invocations.
type TelemetrySummary struct {
	TotalCalls        int            `json:"total_calls"`
	Hits              int            `json:"hits"`
	DaemonCalls       int            `json:"daemon_calls"`
	EstToolCallsSaved int            `json:"est_tool_calls_saved"`
	EstTokensSaved    int            `json:"est_tokens_saved"`
	AvgDurationMs     int64          `json:"avg_duration_ms"`
	ByCommand         map[string]int `json:"by_command,omitempty"`
	ByServer          map[string]int `json:"by_server,omitempty"`
}

// TelemetryPath returns `<root>/.bsq/lsp-telemetry.jsonl`.
func TelemetryPath(root string) string {
	return filepath.Join(root, ".bsq", telemetryFileName)
}

// EstimateSavings returns conservative (toolCallsSaved, tokensSaved) for a successful hit.
func EstimateSavings(command string, hits int, available bool, errMsg string) (int, int) {
	if !available || errMsg != "" || hits <= 0 {
		return 0, 0
	}
	switch command {
	case "def":
		return 2, 1200
	case "refs":
		return 3, 2000
	case "syms":
		return 2, 1500
	case "hover":
		return 1, 800
	default:
		return 0, 0
	}
}

// RecordEvent appends ev to `<root>/.bsq/lsp-telemetry.jsonl`.
func RecordEvent(root string, ev TelemetryEvent) error {
	if strings.TrimSpace(root) == "" {
		return fmt.Errorf("root is required to record lsp telemetry")
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	if ev.EstToolCallsSaved == 0 && ev.EstTokensSaved == 0 {
		ev.EstToolCallsSaved, ev.EstTokensSaved = EstimateSavings(ev.Command, ev.Hits, ev.Available, ev.Err)
	}
	path := TelemetryPath(root)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create lsp telemetry dir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open lsp telemetry file: %w", err)
	}
	defer func() { _ = f.Close() }()

	line, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("marshal lsp telemetry event: %w", err)
	}
	line = append(line, '\n')
	if _, err := f.Write(line); err != nil {
		return fmt.Errorf("write lsp telemetry event: %w", err)
	}
	return nil
}

// LoadTelemetry reads and aggregates `<root>/.bsq/lsp-telemetry.jsonl`.
// If the file does not exist, it returns an empty TelemetrySummary and nil error.
func LoadTelemetry(root string, since *time.Time) (TelemetrySummary, error) {
	if strings.TrimSpace(root) == "" {
		return TelemetrySummary{}, nil
	}
	path := TelemetryPath(root)
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return TelemetrySummary{}, nil
		}
		return TelemetrySummary{}, fmt.Errorf("open lsp telemetry %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	sum := TelemetrySummary{
		ByCommand: make(map[string]int),
		ByServer:  make(map[string]int),
	}
	var totalDuration int64

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 16*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev TelemetryEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		if since != nil && !ev.Timestamp.IsZero() && ev.Timestamp.Before(*since) {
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
	if err := scanner.Err(); err != nil {
		return sum, fmt.Errorf("scan lsp telemetry: %w", err)
	}
	if sum.TotalCalls > 0 {
		sum.AvgDurationMs = totalDuration / int64(sum.TotalCalls)
	}
	if len(sum.ByCommand) == 0 {
		sum.ByCommand = nil
	}
	if len(sum.ByServer) == 0 {
		sum.ByServer = nil
	}
	return sum, nil
}
