package rexosc

import (
	"encoding/base64"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestFormatStatusInvalidState(t *testing.T) {
	if got := FormatStatus(StatusRecord{State: ""}); got != "" {
		t.Fatalf("expected empty string for empty state, got %q", got)
	}
	if got := FormatStatus(StatusRecord{State: "bogus"}); got != "" {
		t.Fatalf("expected empty string for invalid state, got %q", got)
	}
}

func TestFormatStatusWireFormatAndBase64RoundTrip(t *testing.T) {
	prog := 42
	seq := FormatStatus(StatusRecord{
		State:    "working",
		ID:       "cto/builder 1",
		App:      "flightdeck",
		Title:    "Builder #1\n(Go)",
		Msg:      "Running\tgo test\x07 ./...",
		Progress: &prog,
	})

	if !strings.HasPrefix(seq, "\033]7501;") || !strings.HasSuffix(seq, "\033\\") {
		t.Fatalf("unexpected OSC framing: %q", seq)
	}
	body := strings.TrimSuffix(strings.TrimPrefix(seq, "\033]7501;"), "\033\\")
	if strings.Contains(body, " ") {
		t.Fatalf("wire body must not contain spaces: %q", body)
	}

	kv := make(map[string]string)
	for _, part := range strings.Split(body, ":") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			t.Fatalf("malformed pair %q in %q", part, body)
		}
		kv[k] = v
	}

	if kv["state"] != "working" {
		t.Fatalf("state = %q, want working", kv["state"])
	}
	if kv["id"] != "cto/builder-1" {
		t.Fatalf("id = %q, want cto/builder-1", kv["id"])
	}
	if kv["app"] != "flightdeck" {
		t.Fatalf("app = %q, want flightdeck", kv["app"])
	}
	if kv["progress"] != "42" {
		t.Fatalf("progress = %q, want 42", kv["progress"])
	}

	titleBytes, err := base64.StdEncoding.DecodeString(kv["title"])
	if err != nil {
		t.Fatalf("decode title: %v", err)
	}
	if string(titleBytes) != "Builder #1 (Go)" {
		t.Fatalf("decoded title = %q, want %q", string(titleBytes), "Builder #1 (Go)")
	}

	msgBytes, err := base64.StdEncoding.DecodeString(kv["msg"])
	if err != nil {
		t.Fatalf("decode msg: %v", err)
	}
	if string(msgBytes) != "Running go test ./..." {
		t.Fatalf("decoded msg = %q, want %q", string(msgBytes), "Running go test ./...")
	}
}

func TestFormatStatusBlockedKindOnlyWhenBlocked(t *testing.T) {
	blocked := FormatStatus(StatusRecord{
		State: "blocked",
		Kind:  "permission",
		ID:    "approval",
	})
	if !strings.Contains(blocked, "kind=permission") {
		t.Fatalf("expected kind=permission in %q", blocked)
	}

	working := FormatStatus(StatusRecord{
		State: "working",
		Kind:  "permission",
		ID:    "cto",
	})
	if strings.Contains(working, "kind=") {
		t.Fatalf("did not expect kind= when state=working: %q", working)
	}

	invalidKind := FormatStatus(StatusRecord{
		State: "blocked",
		Kind:  "unknown",
	})
	if strings.Contains(invalidKind, "kind=") {
		t.Fatalf("did not expect invalid kind in %q", invalidKind)
	}
}

func TestSanitiseIDSegmentAndLimits(t *testing.T) {
	if got := SanitiseIDSegment(""); got != "worker" {
		t.Fatalf("empty segment = %q, want worker", got)
	}
	if got := SanitiseIDSegment("   "); got != "worker" {
		t.Fatalf("whitespace segment = %q, want worker", got)
	}
	if got := SanitiseIDSegment("my/worker:1!"); got != "my-worker-1-" {
		t.Fatalf("sanitised segment = %q, want my-worker-1-", got)
	}
	long := strings.Repeat("a", 50)
	if got := SanitiseIDSegment(long); len(got) != 32 {
		t.Fatalf("long segment len = %d, want 32", len(got))
	}

	// Max 8 segments and <= 128 total bytes.
	tenSegs := "s1/s2/s3/s4/s5/s6/s7/s8/s9/s10"
	seq := FormatStatus(StatusRecord{State: "working", ID: tenSegs})
	if strings.Contains(seq, "s9") {
		t.Fatalf("expected max 8 segments, got %q", seq)
	}
	if !strings.Contains(seq, "id=s1/s2/s3/s4/s5/s6/s7/s8") {
		t.Fatalf("expected 8 segments, got %q", seq)
	}
}

func TestSanitiseSingleLineControlCharsAndUTF8(t *testing.T) {
	raw := "hello\x00world\x1f!\x7fnext\u0085line\t  spaced"
	got := SanitiseSingleLine(raw, 200)
	want := "hello world ! next line spaced"
	if got != want {
		t.Fatalf("SanitiseSingleLine = %q, want %q", got, want)
	}

	// 4-byte emoji truncation must stay valid UTF-8 and <= maxBytes.
	emojis := strings.Repeat("🚀", 10) // 40 bytes
	trunc := SanitiseSingleLine(emojis, 10)
	if len(trunc) > 10 || !utf8.ValidString(trunc) {
		t.Fatalf("invalid UTF-8 truncation: len=%d valid=%v %q", len(trunc), utf8.ValidString(trunc), trunc)
	}
	if trunc != "🚀🚀" {
		t.Fatalf("expected 2 emojis (8 bytes), got %q", trunc)
	}
}

func TestFormatStatusLengthLimits(t *testing.T) {
	seq := FormatStatus(StatusRecord{
		State: "working",
		App:   "flightdeck",
		Title: strings.Repeat("t", 500),
		Msg:   strings.Repeat("m", 5000),
	})
	if len(seq) > maxSequenceBytes {
		t.Fatalf("sequence exceeded %d bytes: %d", maxSequenceBytes, len(seq))
	}
	body := strings.TrimSuffix(strings.TrimPrefix(seq, "\033]7501;"), "\033\\")
	for _, part := range strings.Split(body, ":") {
		k, v, _ := strings.Cut(part, "=")
		switch k {
		case "title":
			dec, err := base64.StdEncoding.DecodeString(v)
			if err != nil || len(dec) > 192 {
				t.Fatalf("title exceeded 192 decoded bytes or failed decode: len=%d err=%v", len(dec), err)
			}
		case "msg":
			dec, err := base64.StdEncoding.DecodeString(v)
			if err != nil || len(dec) > 2048 {
				t.Fatalf("msg exceeded 2048 decoded bytes or failed decode: len=%d err=%v", len(dec), err)
			}
		}
	}
}

func TestFormatClear(t *testing.T) {
	if got := FormatClear(""); got != "\033]7501;state=clear\033\\" {
		t.Fatalf("FormatClear(\"\") = %q", got)
	}
	if got := FormatClear("cto/builder 1"); got != "\033]7501;state=clear:id=cto/builder-1\033\\" {
		t.Fatalf("FormatClear(id) = %q", got)
	}
	if got := FormatStatus(StatusRecord{State: "clear", ID: "approval"}); got != "\033]7501;state=clear:id=approval\033\\" {
		t.Fatalf("FormatStatus(clear) = %q", got)
	}
}
