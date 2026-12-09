package dash

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func parseOSC7501Sequences(t *testing.T, raw string) []map[string]string {
	t.Helper()
	var seqs []map[string]string
	rest := raw
	for len(rest) > 0 {
		start := strings.Index(rest, "\033]7501;")
		if start < 0 {
			break
		}
		rest = rest[start+len("\033]7501;"):]
		end := strings.Index(rest, "\033\\")
		if end < 0 {
			t.Fatalf("unterminated OSC 7501 sequence in %q", raw)
		}
		body := rest[:end]
		rest = rest[end+len("\033\\"):]
		kv := make(map[string]string)
		for _, part := range strings.Split(body, ":") {
			k, v, ok := strings.Cut(part, "=")
			if !ok {
				t.Fatalf("malformed pair %q in %q", part, body)
			}
			kv[k] = v
		}
		seqs = append(seqs, kv)
	}
	return seqs
}

func decodeB64(t *testing.T, s string) string {
	t.Helper()
	if s == "" {
		return ""
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		t.Fatalf("decode base64 %q: %v", s, err)
	}
	return string(b)
}

func TestStatusEmitterDiffAndLifecycle(t *testing.T) {
	var buf bytes.Buffer
	em := NewStatusEmitter(&buf)

	snap1 := Snapshot{
		SwarmTitle: "OSC7501 Epic",
		Agents: []AgentSummary{
			{Name: "chief", Role: "chief", State: StateWorking, LastAction: "Coordinating"},
			{Name: "cto", Role: "cto", State: StateWorking, LastAction: "Reviewing PR #1"},
			{Name: "b1", Role: "worker", State: StateWaiting, Task: "Build parser"},
			{Name: "b2", Role: "worker", State: StateError, LastAction: "go test failed"},
		},
	}

	em.Emit(snap1)
	seqs := parseOSC7501Sequences(t, buf.String())
	if len(seqs) != 4 {
		t.Fatalf("expected 4 records (root, cto, cto/b1, cto/b2), got %d: %v", len(seqs), seqs)
	}

	byID := make(map[string]map[string]string)
	for _, s := range seqs {
		byID[s["id"]] = s
	}

	if byID[""]["state"] != "working" || byID[""]["app"] != "flightdeck" {
		t.Fatalf("unexpected root record: %v", byID[""])
	}
	if byID["cto"]["state"] != "working" || decodeB64(t, byID["cto"]["title"]) != "cto" {
		t.Fatalf("unexpected cto record: %v", byID["cto"])
	}
	if byID["cto/b1"]["state"] != "idle" || decodeB64(t, byID["cto/b1"]["msg"]) != "Build parser" {
		t.Fatalf("unexpected cto/b1 record: %v", byID["cto/b1"])
	}
	if byID["cto/b2"]["state"] != "error" || decodeB64(t, byID["cto/b2"]["msg"]) != "go test failed" {
		t.Fatalf("unexpected cto/b2 record: %v", byID["cto/b2"])
	}

	// Identical snapshot must emit nothing.
	buf.Reset()
	em.Emit(snap1)
	if buf.Len() != 0 {
		t.Fatalf("expected zero bytes on identical snapshot, got %q", buf.String())
	}

	// Kill b2 and transition cto to waiting -> clears cto/b2, updates cto and root.
	buf.Reset()
	snap2 := Snapshot{
		SwarmTitle: "OSC7501 Epic",
		Agents: []AgentSummary{
			{Name: "cto", Role: "cto", State: StateWaiting, LastAction: "Waiting on builders"},
			{Name: "b1", Role: "worker", State: StateWaiting, Task: "Build parser"},
			{Name: "b2", Role: "worker", State: StateKilled},
		},
	}
	em.Emit(snap2)
	seqs2 := parseOSC7501Sequences(t, buf.String())
	if len(seqs2) != 3 {
		t.Fatalf("expected 3 updates (clear cto/b2, root idle, cto idle), got %d: %v", len(seqs2), seqs2)
	}
	if seqs2[0]["state"] != "clear" || seqs2[0]["id"] != "cto/b2" {
		t.Fatalf("expected clear for cto/b2 first, got %v", seqs2[0])
	}
	if seqs2[1]["id"] != "" || seqs2[1]["state"] != "idle" {
		t.Fatalf("expected root idle, got %v", seqs2[1])
	}
	if seqs2[2]["id"] != "cto" || seqs2[2]["state"] != "idle" {
		t.Fatalf("expected cto idle, got %v", seqs2[2])
	}

	// ClearAll emits root clear and resets state so next Emit re-sends.
	buf.Reset()
	em.ClearAll()
	if buf.String() != "\033]7501;state=clear\033\\" {
		t.Fatalf("ClearAll = %q", buf.String())
	}
	buf.Reset()
	em.Emit(snap2)
	if buf.Len() == 0 {
		t.Fatalf("expected Emit after ClearAll to re-emit state")
	}
}

func TestStatusEmitterEscalationApprovalLifecycle(t *testing.T) {
	var buf bytes.Buffer
	em := NewStatusEmitter(&buf)
	t0 := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

	esc := DetectActiveEscalation([]BoardPost{
		{Seq: 1, Time: t0, Agent: "cto", Summary: "@coordinator [escalate] Breaking API change in PR #4"},
	})
	if esc == nil {
		t.Fatal("expected active escalation")
	}

	em.Emit(Snapshot{ActiveEscalation: esc})
	seqs := parseOSC7501Sequences(t, buf.String())
	var approval map[string]string
	for _, s := range seqs {
		if s["id"] == "approval" {
			approval = s
		}
	}
	if approval == nil {
		t.Fatalf("expected id=approval record, got %v", seqs)
	}
	if approval["state"] != "blocked" || approval["kind"] != "permission" {
		t.Fatalf("unexpected approval state/kind: %v", approval)
	}
	if decodeB64(t, approval["title"]) != "Approval needed" {
		t.Fatalf("unexpected approval title: %q", decodeB64(t, approval["title"]))
	}
	if !strings.Contains(decodeB64(t, approval["msg"]), "cto: Breaking API change in PR #4") {
		t.Fatalf("unexpected approval msg: %q", decodeB64(t, approval["msg"]))
	}

	// Resolving escalation with [approved] clears id=approval.
	buf.Reset()
	cleared := DetectActiveEscalation([]BoardPost{
		{Seq: 1, Time: t0, Agent: "cto", Summary: "@coordinator [escalate] Breaking API change in PR #4"},
		{Seq: 2, Time: t0.Add(time.Second), Agent: "coordinator", Summary: "@cto [approved] Go ahead"},
	})
	if cleared != nil {
		t.Fatalf("expected escalation to be cleared, got %+v", cleared)
	}
	em.Emit(Snapshot{ActiveEscalation: cleared})
	seqs2 := parseOSC7501Sequences(t, buf.String())
	if len(seqs2) != 1 || seqs2[0]["state"] != "clear" || seqs2[0]["id"] != "approval" {
		t.Fatalf("expected clear for id=approval, got %v", seqs2)
	}
}
