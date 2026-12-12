package web

import (
	"strings"
	"testing"
)

func TestSummariseApproval_PreToolUse(t *testing.T) {
	t.Run("git push with branch", func(t *testing.T) {
		ap := PendingApproval{
			Channel: ChannelIPC,
			Host:    "local",
			Session: "BS-app",
			BlockID: "builder-1",
			Kind:    "permission",
			Title:   "PreToolUse run_command",
			Summary: "git push origin feat/xyz requires approval",
			Excerpt: "$ git push origin feat/xyz\nEnumerating objects: 5, done.",
			HeadSHA: "abcdef123456",
		}
		sum := SummariseApproval(ap)
		if sum.Action != "Run git push on branch feat/xyz" {
			t.Fatalf("Action = %q, want %q", sum.Action, "Run git push on branch feat/xyz")
		}
		if sum.RiskClass != RiskHigh {
			t.Fatalf("RiskClass = %q, want %q", sum.RiskClass, RiskHigh)
		}
		if !strings.Contains(sum.Target, "local/BS-app") || !strings.Contains(sum.Target, "abcdef1") {
			t.Fatalf("Target = %q, want session and head SHA", sum.Target)
		}
		if sum.Trigger != "git push origin feat/xyz requires approval" {
			t.Fatalf("Trigger = %q", sum.Trigger)
		}
		if !strings.Contains(sum.RawContext, "Enumerating objects") {
			t.Fatalf("RawContext = %q, expected excerpt", sum.RawContext)
		}
	})

	t.Run("generic tool", func(t *testing.T) {
		ap := PendingApproval{
			Channel: ChannelIPC,
			Host:    "local",
			Session: "BS-app",
			Kind:    "permission",
			Title:   "PreToolUse edit_file",
			Summary: "Path outside worktree grant",
		}
		sum := SummariseApproval(ap)
		if sum.Action != "Allow edit_file in BS-app" {
			t.Fatalf("Action = %q, want %q", sum.Action, "Allow edit_file in BS-app")
		}
		if sum.RiskClass != RiskMedium {
			t.Fatalf("RiskClass = %q, want %q", sum.RiskClass, RiskMedium)
		}
		if sum.Trigger != "Path outside worktree grant" {
			t.Fatalf("Trigger = %q", sum.Trigger)
		}
	})
}

func TestSummariseApproval_EscalationCard(t *testing.T) {
	ap := PendingApproval{
		Channel: ChannelEscalation,
		Host:    "local",
		Session: "BS-app",
		Kind:    "escalation",
		Title:   "Escalation from cto",
		Summary: "[escalate] PR #42 needs approval\n1. Why this needs your approval: security/secrets\n2. Blast radius: PR #42, +120/-14 across 3 files\n3. Verification status: go test -race PASS\n4. Decision needed & CTO recommendation: Approve PR #42 merge",
		HeadSHA: "1234567890",
	}
	sum := SummariseApproval(ap)
	if sum.Action != "Approve PR #42 merge" {
		t.Fatalf("Action = %q, want %q", sum.Action, "Approve PR #42 merge")
	}
	if sum.Target != "PR #42, +120/-14 across 3 files" {
		t.Fatalf("Target = %q", sum.Target)
	}
	if sum.Trigger != "security/secrets" {
		t.Fatalf("Trigger = %q", sum.Trigger)
	}
	if sum.RiskClass != RiskCritical {
		t.Fatalf("RiskClass = %q, want %q", sum.RiskClass, RiskCritical)
	}
}

func TestSummariseApproval_PMTriage(t *testing.T) {
	ap := PendingApproval{
		Channel: ChannelIPC,
		Host:    "local",
		Session: "BS-PM-app",
		BlockID: "triage",
		Kind:    "escalation",
		Title:   "[Triage] Approve owner/repo #42 (issue)?",
		Summary: "External issue from contributor: Crash on startup",
	}
	sum := SummariseApproval(ap)
	if sum.Action != "Approve external issue triage for owner/repo #42" {
		t.Fatalf("Action = %q", sum.Action)
	}
	if !strings.Contains(sum.Target, "owner/repo #42") {
		t.Fatalf("Target = %q", sum.Target)
	}
	if sum.Trigger != "External issue from contributor: Crash on startup" {
		t.Fatalf("Trigger = %q", sum.Trigger)
	}
	if sum.RiskClass != RiskMedium {
		t.Fatalf("RiskClass = %q, want %q", sum.RiskClass, RiskMedium)
	}
}

func TestSummariseApproval_RexOSC(t *testing.T) {
	t.Run("interactive permission", func(t *testing.T) {
		ap := PendingApproval{
			Channel: ChannelRexOSC,
			Host:    "local",
			Session: "BS-app",
			BlockID: "blk-1",
			Kind:    "permission",
			App:     "agy",
			Title:   "Blocked in BS-app",
			Summary: "Allow tool execution?",
			Excerpt: "Allow tool execution?\n1. Yes\n2. No\nRAW_TERMINAL_DUMP_LINE",
		}
		sum := SummariseApproval(ap)
		if sum.Action != "Allow tool execution?" {
			t.Fatalf("Action = %q", sum.Action)
		}
		if sum.RiskClass != RiskMedium {
			t.Fatalf("RiskClass = %q", sum.RiskClass)
		}
		if !strings.Contains(sum.RawContext, "RAW_TERMINAL_DUMP_LINE") {
			t.Fatalf("RawContext missing excerpt: %q", sum.RawContext)
		}
	})

	t.Run("auth prompt", func(t *testing.T) {
		ap := PendingApproval{
			Channel: ChannelRexOSC,
			Host:    "local",
			Session: "BS-app",
			Kind:    "auth",
			App:     "claude",
			Title:   "Login required",
		}
		sum := SummariseApproval(ap)
		if sum.Action != "Authenticate session BS-app" {
			t.Fatalf("Action = %q", sum.Action)
		}
		if sum.RiskClass != RiskHigh {
			t.Fatalf("RiskClass = %q", sum.RiskClass)
		}
	})
}

func TestFormatPushNotification_ConciseAndNoRawDumps(t *testing.T) {
	ap := PendingApproval{
		Channel: ChannelRexOSC,
		Host:    "local",
		Session: "BS-app",
		BlockID: "blk-1",
		Kind:    "permission",
		App:     "agy",
		Title:   "PreToolUse run_command",
		Summary: "git push origin feat/xyz requires approval",
		Excerpt: "RAW_TERMINAL_DUMP_LINE_1\nRAW_TERMINAL_DUMP_LINE_2\nRAW_TERMINAL_DUMP_LINE_3",
	}
	title, body := FormatPushNotification(ap)
	if !strings.Contains(title, "[BS-app]") || !strings.Contains(title, "Run git push on branch feat/xyz") {
		t.Fatalf("title = %q", title)
	}
	if strings.Contains(body, "RAW_TERMINAL_DUMP") || strings.Contains(title, "RAW_TERMINAL_DUMP") {
		t.Fatalf("push notification leaked raw terminal dump: title=%q body=%q", title, body)
	}
	if strings.Contains(body, "\n") || strings.Contains(title, "\n") {
		t.Fatalf("push notification must be single-line: title=%q body=%q", title, body)
	}
}
