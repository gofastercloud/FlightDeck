package runtime

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/rexosc"
)

func TestNewDriver(t *testing.T) {
	drv, err := NewDriver(DriverOptions{})
	if err != nil {
		t.Fatalf("NewDriver(default) error: %v", err)
	}
	if drv.Name() != RuntimeRex {
		t.Fatalf("NewDriver(default).Name() = %q, want %q", drv.Name(), RuntimeRex)
	}

	drv, err = NewDriver(DriverOptions{Runtime: "REX"})
	if err != nil {
		t.Fatalf("NewDriver(REX) error: %v", err)
	}
	if drv.Name() != RuntimeRex {
		t.Fatalf("NewDriver(REX).Name() = %q, want %q", drv.Name(), RuntimeRex)
	}

	hdrv, herr := NewDriver(DriverOptions{Runtime: RuntimeHeadless})
	if goruntime.GOOS == "linux" {
		if herr != nil {
			t.Fatalf("NewDriver(headless) on linux error: %v", herr)
		}
		if hdrv.Name() != RuntimeHeadless {
			t.Fatalf("NewDriver(headless).Name() = %q, want %q", hdrv.Name(), RuntimeHeadless)
		}
	} else if herr == nil {
		t.Fatalf("NewDriver(headless) on %s expected error, got nil", goruntime.GOOS)
	}

	if _, err := NewDriver(DriverOptions{Runtime: "docker"}); err == nil {
		t.Fatal("NewDriver(docker) expected error, got nil")
	}
}

func TestOSCTap_7501AndSplitChunks(t *testing.T) {
	var statuses []rexosc.StatusRecord
	tap := NewOSCTap(DefaultRingBufferBytes, func(rec rexosc.StatusRecord) {
		statuses = append(statuses, rec)
	}, nil, nil)

	titleB64 := base64.StdEncoding.EncodeToString([]byte("Build Step"))
	msgB64 := base64.StdEncoding.EncodeToString([]byte("Running tests"))

	stream := strings.Join([]string{
		"\x1b[32mhello\x1b[0m\n",
		fmt.Sprintf("\x1b]7501;state=working:id=builder-1:app=agy:progress=45:title=%s:msg=%s\x1b\\", titleB64, msgB64),
		"plain line\n",
		"\x1b]7501;state=blocked:kind=permission\x07",
		"\x1b]7501;state=done\x1b\\",
		"\x1b]7501;state=clear\x1b\\",
	}, "")

	// Feed 1 byte at a time to exercise arbitrary Read chunk boundaries.
	for i := 0; i < len(stream); i++ {
		if _, err := tap.Write([]byte{stream[i]}); err != nil {
			t.Fatalf("tap.Write byte %d: %v", i, err)
		}
	}

	if len(statuses) != 4 {
		t.Fatalf("len(statuses) = %d, want 4", len(statuses))
	}
	if statuses[0].State != "working" || statuses[0].ID != "builder-1" || statuses[0].App != "agy" {
		t.Fatalf("unexpected status[0]: %+v", statuses[0])
	}
	if statuses[0].Progress == nil || *statuses[0].Progress != 45 {
		t.Fatalf("unexpected progress: %+v", statuses[0].Progress)
	}
	if statuses[0].Title != "Build Step" || statuses[0].Msg != "Running tests" {
		t.Fatalf("unexpected decoded title/msg: %q / %q", statuses[0].Title, statuses[0].Msg)
	}
	if statuses[1].State != "blocked" || statuses[1].Kind != "permission" {
		t.Fatalf("unexpected status[1]: %+v", statuses[1])
	}
	if statuses[2].State != "done" || statuses[3].State != "clear" {
		t.Fatalf("unexpected status[2..3]: %+v %+v", statuses[2], statuses[3])
	}
	if got := tap.Status(); got != StatusUnknown {
		t.Fatalf("tap.Status() after clear = %q, want %q", got, StatusUnknown)
	}

	if got := tap.TailLines(10); got != "hello\nplain line" {
		t.Fatalf("tap.TailLines(10) = %q, want %q", got, "hello\nplain line")
	}
}

func TestOSCTap_7577(t *testing.T) {
	var resumes []OSC7577Record
	tap := NewOSCTap(DefaultRingBufferBytes, nil, func(rec OSC7577Record) {
		resumes = append(resumes, rec)
	}, nil)

	arg0 := base64.StdEncoding.EncodeToString([]byte("bsq"))
	arg1 := base64.StdEncoding.EncodeToString([]byte("dash"))
	cwd := base64.StdEncoding.EncodeToString([]byte("/workspace/app"))
	seq := fmt.Sprintf("\x1b]7577;pid=4242:time=1700000000:argv=%s,%s:cwd=%s:mac=deadbeef\x1b\\", arg0, arg1, cwd)
	clr := "\x1b]7577;pid=4242:time=1700000005:clear=1:mac=cafebabe\x07"

	if _, err := tap.Write([]byte(seq + clr)); err != nil {
		t.Fatalf("tap.Write: %v", err)
	}
	if len(resumes) != 2 {
		t.Fatalf("len(resumes) = %d, want 2", len(resumes))
	}
	if resumes[0].PID != 4242 || resumes[0].Cwd != "/workspace/app" || len(resumes[0].Argv) != 2 || resumes[0].Argv[1] != "dash" {
		t.Fatalf("unexpected resume[0]: %+v", resumes[0])
	}
	if !resumes[1].Clear || resumes[1].PID != 4242 {
		t.Fatalf("unexpected resume[1]: %+v", resumes[1])
	}
}

func TestOSCTap_QueryReplies(t *testing.T) {
	var replies []string
	tap := NewOSCTap(DefaultRingBufferBytes, nil, nil, func(b []byte) {
		replies = append(replies, string(b))
	})

	_, _ = tap.Write([]byte("\x1b]7501;?\x1b\\\x1b]7577;?\x07\x1b[c"))
	want := []string{"\x1b]7501;ok\x1b\\", "\x1b]7577;ok\x1b\\", "\x1b[?1;2c"}
	if len(replies) != len(want) {
		t.Fatalf("replies = %q, want %q", replies, want)
	}
	for i := range want {
		if replies[i] != want[i] {
			t.Fatalf("reply[%d] = %q, want %q", i, replies[i], want[i])
		}
	}
}

func TestOSCTap_RingBufferWrapAndTailLines(t *testing.T) {
	tap := NewOSCTap(0, nil, nil, nil)
	if cap(tap.ring.buf) != DefaultRingBufferBytes {
		t.Fatalf("default ring capacity = %d, want %d", cap(tap.ring.buf), DefaultRingBufferBytes)
	}

	// Write > 64 KiB of numbered lines with ANSI colour escapes.
	var sb strings.Builder
	for i := 1; i <= 2500; i++ {
		fmt.Fprintf(&sb, "\x1b[36mline-%04d-abcdefghijklmnopqrstuvwxyz0123456789\x1b[0m\n", i)
	}
	if _, err := tap.Write([]byte(sb.String())); err != nil {
		t.Fatalf("tap.Write: %v", err)
	}
	if len(tap.String()) != DefaultRingBufferBytes {
		t.Fatalf("wrapped ring len = %d, want %d", len(tap.String()), DefaultRingBufferBytes)
	}

	tail := tap.TailLines(25)
	gotLines := strings.Split(tail, "\n")
	if len(gotLines) != 25 {
		t.Fatalf("len(TailLines(25)) = %d, want 25", len(gotLines))
	}
	if gotLines[0] != "line-2476-abcdefghijklmnopqrstuvwxyz0123456789" {
		t.Fatalf("first tail line = %q", gotLines[0])
	}
	if gotLines[24] != "line-2500-abcdefghijklmnopqrstuvwxyz0123456789" {
		t.Fatalf("last tail line = %q", gotLines[24])
	}
}

func TestRexDriver_MockRunner(t *testing.T) {
	var calls [][]string
	drv := NewRexDriver(RexDriverOptions{
		Host: "pi-remote",
		Runner: func(_ context.Context, args []string) ([]byte, error) {
			calls = append(calls, append([]string(nil), args...))
			switch {
			case containsArg(args, "ls") && !containsArg(args, "block"):
				return []byte(`{"sessions":[{"name":"BS-Existing"}]}`), nil
			case containsArg(args, "new"):
				return []byte(`{"session":"BS-New"}`), nil
			case containsArg(args, "run"):
				return []byte(`{"block_id":"blk-99"}`), nil
			case containsArg(args, "block") && containsArg(args, "ls"):
				return []byte(`{"blocks":[{"block_id":"blk-99","label":"cto","pid":1234,"pgid":1234,"status":"working"}]}`), nil
			case containsArg(args, "capture"):
				return []byte("l1\nl2\nl3\nl4\n"), nil
			default:
				return []byte("ok"), nil
			}
		},
	})

	ctx := context.Background()
	if err := drv.EnsureSession(ctx, "BS-Existing", "/tmp/work"); err != nil {
		t.Fatalf("EnsureSession(existing): %v", err)
	}
	if err := drv.EnsureSession(ctx, "BS-New", "/tmp/work"); err != nil {
		t.Fatalf("EnsureSession(new): %v", err)
	}

	blockID, err := drv.SpawnBlock(ctx, BlockSpec{
		Session: "BS-New",
		Label:   "cto",
		Workdir: "/tmp/work",
		Argv:    []string{"claude", "--print"},
		Env:     map[string]string{"B": "2", "A": "1"},
	})
	if err != nil {
		t.Fatalf("SpawnBlock: %v", err)
	}
	if blockID != "blk-99" {
		t.Fatalf("blockID = %q, want blk-99", blockID)
	}

	blocks, err := drv.ListBlocks(ctx, "BS-New")
	if err != nil {
		t.Fatalf("ListBlocks: %v", err)
	}
	if len(blocks) != 1 || blocks[0].OSC7501 != StatusWorking || !blocks[0].Alive {
		t.Fatalf("unexpected blocks: %+v", blocks)
	}

	if err := drv.SendInput(ctx, "BS-New", "blk-99", []byte("hello\n")); err != nil {
		t.Fatalf("SendInput: %v", err)
	}

	tail, err := drv.CaptureTail(ctx, "BS-New", "blk-99", 2)
	if err != nil {
		t.Fatalf("CaptureTail: %v", err)
	}
	if tail != "l3\nl4" {
		t.Fatalf("CaptureTail(2) = %q, want %q", tail, "l3\nl4")
	}

	if err := drv.CloseBlock(ctx, "BS-New", "blk-99"); err != nil {
		t.Fatalf("CloseBlock: %v", err)
	}

	if err := drv.TransferFile(ctx, "/local/a.txt", ":/remote/a.txt"); err != nil {
		t.Fatalf("TransferFile(remote): %v", err)
	}

	// Verify local atomic TransferFile when Host is empty.
	localDrv := NewRexDriver(RexDriverOptions{
		Runner: func(_ context.Context, _ []string) ([]byte, error) {
			return nil, errors.New("runner should not be called for local TransferFile")
		},
	})
	tmpDir := t.TempDir()
	src := filepath.Join(tmpDir, "src.txt")
	dst := filepath.Join(tmpDir, "sub", "dst.txt")
	if err := os.WriteFile(src, []byte("payload"), 0o640); err != nil {
		t.Fatalf("write src: %v", err)
	}
	if err := localDrv.TransferFile(ctx, src, dst); err != nil {
		t.Fatalf("TransferFile(local): %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "payload" {
		t.Fatalf("local TransferFile read = (%q, %v), want payload", string(got), err)
	}

	if len(calls) < 7 {
		t.Fatalf("expected >= 7 runner calls, got %d", len(calls))
	}
}

func containsArg(args []string, target string) bool {
	for _, a := range args {
		if a == target {
			return true
		}
	}
	return false
}

func TestHeadlessPTYDriver_Linux(t *testing.T) {
	if goruntime.GOOS != "linux" {
		t.Skip("linux /dev/ptmx integration test (#281)")
	}

	drv, err := NewHeadlessPTYDriver(HeadlessOptions{})
	if err != nil {
		t.Fatalf("NewHeadlessPTYDriver: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := drv.EnsureSession(ctx, "BS-Headless", t.TempDir()); err != nil {
		t.Fatalf("EnsureSession: %v", err)
	}

	script := `printf '\033]7501;state=working\033\\booted\n'; IFS= read -r line; printf 'echo:%s\n' "$line"; printf '\033]7501;state=done\033\\'; sleep 30`
	blockID, err := drv.SpawnBlock(ctx, BlockSpec{
		Session: "BS-Headless",
		Label:   "worker",
		Argv:    []string{"sh", "-c", script},
	})
	if err != nil {
		t.Fatalf("SpawnBlock: %v", err)
	}

	waitUntil(t, 3*time.Second, func() bool {
		tail, _ := drv.CaptureTail(ctx, "BS-Headless", blockID, 10)
		return strings.Contains(tail, "booted")
	})

	if err := drv.SendInput(ctx, "BS-Headless", blockID, []byte("ping\n")); err != nil {
		t.Fatalf("SendInput: %v", err)
	}

	waitUntil(t, 3*time.Second, func() bool {
		blocks, err := drv.ListBlocks(ctx, "BS-Headless")
		if err != nil || len(blocks) != 1 {
			return false
		}
		tail, _ := drv.CaptureTail(ctx, "BS-Headless", blockID, 10)
		return blocks[0].OSC7501 == StatusDone && strings.Contains(tail, "echo:ping")
	})

	if err := drv.CloseBlock(ctx, "BS-Headless", blockID); err != nil {
		t.Fatalf("CloseBlock: %v", err)
	}

	blocks, err := drv.ListBlocks(ctx, "BS-Headless")
	if err != nil {
		t.Fatalf("ListBlocks after close: %v", err)
	}
	if len(blocks) != 0 {
		t.Fatalf("expected 0 blocks after CloseBlock, got %d", len(blocks))
	}
}

func waitUntil(t *testing.T, timeout time.Duration, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("condition not met within %s", timeout)
}
