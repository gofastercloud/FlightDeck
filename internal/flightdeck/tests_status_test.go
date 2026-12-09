package flightdeck

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func parseSingleOSC7501(t *testing.T, seq string) map[string]string {
	t.Helper()
	if !strings.HasPrefix(seq, "\033]7501;") || !strings.HasSuffix(seq, "\033\\") {
		t.Fatalf("unexpected OSC 7501 framing: %q", seq)
	}
	body := strings.TrimSuffix(strings.TrimPrefix(seq, "\033]7501;"), "\033\\")
	kv := make(map[string]string)
	for _, part := range strings.Split(body, ":") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			t.Fatalf("malformed pair %q in %q", part, body)
		}
		kv[k] = v
	}
	return kv
}

func TestFormatTestStatusOSC(t *testing.T) {
	t.Run("running", func(t *testing.T) {
		seq := FormatTestStatusOSC(TestResult{
			Status: "RUNNING",
			Cmd:    "go test -timeout 2m ./...",
		})
		kv := parseSingleOSC7501(t, seq)
		if kv["state"] != "working" || kv["app"] != "flightdeck-tests" {
			t.Fatalf("unexpected running kv: %v", kv)
		}
		msg, err := base64.StdEncoding.DecodeString(kv["msg"])
		if err != nil || string(msg) != "go test -timeout 2m ./..." {
			t.Fatalf("unexpected running msg: %q err=%v", string(msg), err)
		}
	})

	t.Run("pass", func(t *testing.T) {
		seq := FormatTestStatusOSC(TestResult{
			Status:   "PASS",
			Duration: 1234 * time.Millisecond,
		})
		kv := parseSingleOSC7501(t, seq)
		if kv["state"] != "done" || kv["app"] != "flightdeck-tests" {
			t.Fatalf("unexpected pass kv: %v", kv)
		}
		msg, err := base64.StdEncoding.DecodeString(kv["msg"])
		if err != nil || string(msg) != "PASS (1.2s)" {
			t.Fatalf("unexpected pass msg: %q err=%v", string(msg), err)
		}
	})

	t.Run("error_dash_fail", func(t *testing.T) {
		seq := FormatTestStatusOSC(TestResult{
			Status: "FAIL",
			Output: "=== RUN TestFoo\n--- FAIL: TestFoo (0.01s)\n    foo_test.go:10: boom\nFAIL\texample.com/pkg\n",
		})
		kv := parseSingleOSC7501(t, seq)
		if kv["state"] != "error" || kv["app"] != "flightdeck-tests" {
			t.Fatalf("unexpected fail kv: %v", kv)
		}
		msg, err := base64.StdEncoding.DecodeString(kv["msg"])
		if err != nil || string(msg) != "--- FAIL: TestFoo (0.01s)" {
			t.Fatalf("unexpected fail msg: %q err=%v", string(msg), err)
		}
	})

	t.Run("error_fail_prefix", func(t *testing.T) {
		seq := FormatTestStatusOSC(TestResult{
			Status: "FAIL",
			Output: "ok  \texample.com/a\nFAIL\texample.com/b [build failed]\n",
		})
		kv := parseSingleOSC7501(t, seq)
		msg, err := base64.StdEncoding.DecodeString(kv["msg"])
		if err != nil || string(msg) != "FAIL example.com/b [build failed]" {
			t.Fatalf("unexpected fail msg: %q err=%v", string(msg), err)
		}
	})

	t.Run("error_last_non_empty_line_sanitised", func(t *testing.T) {
		seq := FormatTestStatusOSC(TestResult{
			Status: "FAIL",
			Output: "compiling...\npanic:\x07 unexpected\teof\n\n",
		})
		kv := parseSingleOSC7501(t, seq)
		msg, err := base64.StdEncoding.DecodeString(kv["msg"])
		if err != nil || string(msg) != "panic: unexpected eof" {
			t.Fatalf("unexpected fallback msg: %q err=%v", string(msg), err)
		}
	})

	t.Run("none", func(t *testing.T) {
		seq := FormatTestStatusOSC(TestResult{Status: "NONE"})
		kv := parseSingleOSC7501(t, seq)
		if kv["state"] != "idle" || kv["app"] != "flightdeck-tests" {
			t.Fatalf("unexpected none kv: %v", kv)
		}
	})
}
