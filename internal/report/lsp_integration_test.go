package report

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/lsp"
)

func TestRetroAndStatsSurfaceLSPTelemetry(t *testing.T) {
	workdir := t.TempDir()

	// Empty telemetry returns nil for retro.
	if got := CollectLSPSummary(workdir); got != nil {
		t.Fatalf("expected nil RetroLSPSummary when empty, got %+v", got)
	}

	if err := lsp.RecordEvent(workdir, lsp.TelemetryEvent{
		Timestamp:  time.Now().UTC(),
		Command:    "def",
		Server:     "gopls",
		DurationMs: 15,
		Hits:       1,
		Available:  true,
		DaemonUsed: true,
	}); err != nil {
		t.Fatalf("RecordEvent: %v", err)
	}

	ls := CollectLSPSummary(workdir)
	if ls == nil || ls.TotalCalls != 1 || ls.EstTokensSaved != 1200 {
		t.Fatalf("unexpected RetroLSPSummary: %+v", ls)
	}

	md := RenderRetro([]RetroSwarm{
		{
			CoordConvID: "c1",
			LSPSummary:  ls,
		},
	})
	if !strings.Contains(md, "### LSP Navigation Summary") || !strings.Contains(md, "1200") {
		t.Fatalf("expected LSP Navigation Summary in retro markdown, got:\n%s", md)
	}

	// Verify Stats integration.
	report, err := CollectStats(context.Background(), StatsOptions{
		Scope:   StatsScopeRepo,
		Workdir: workdir,
		Since:   "7d",
	}, &StatsDeps{
		Now:         time.Now,
		Getenv:      func(string) string { return "" },
		ResolveRepo: func(string) (string, string, error) { return "gofastercloud/test", workdir, nil },
		FetchPRs:    func(context.Context, string, *time.Time) ([]StatsPR, error) { return nil, nil },
	})
	if err != nil {
		t.Fatalf("CollectStats: %v", err)
	}
	if report.Totals.LSP.Calls != 1 || report.Totals.LSP.EstTokensSaved != 1200 {
		t.Fatalf("unexpected StatsTotals.LSP: %+v", report.Totals.LSP)
	}
	txt := FormatStatsText(report)
	if !strings.Contains(txt, "LSP:") || !strings.Contains(txt, "saved_tok=1200") {
		t.Fatalf("expected LSP line in FormatStatsText, got:\n%s", txt)
	}
}
