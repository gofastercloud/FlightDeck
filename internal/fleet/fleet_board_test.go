package fleet

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFleetBoardAppendAndRead(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_STATE_HOME", xdg)

	if _, err := bsq.AppendFleetMessage("", "a", "b", "hi"); err == nil {
		t.Fatal("expected error for empty project")
	}
	if _, err := bsq.AppendFleetMessage("bad/proj", "a", "b", "hi"); err == nil {
		t.Fatal("expected error for invalid project")
	}
	if _, err := bsq.AppendFleetMessage("Alpha", "a", "b", "   "); err == nil {
		t.Fatal("expected error for empty text")
	}

	// Empty board returns nil, nil.
	msgs, err := bsq.ReadFleetMessages("Alpha", 0, "")
	if err != nil {
		t.Fatalf("ReadFleetMessages on empty board: %v", err)
	}
	if len(msgs) != 0 {
		t.Fatalf("expected 0 messages, got %d", len(msgs))
	}

	m1, err := bsq.AppendFleetMessage("Alpha", "", "", "broadcast hello")
	if err != nil {
		t.Fatalf("AppendFleetMessage #1: %v", err)
	}
	if m1.Seq != 1 || m1.From != "unknown" || m1.To != "@all" || m1.Project != "Alpha" {
		t.Fatalf("unexpected m1: %+v", m1)
	}
	if _, err := time.Parse(time.RFC3339, m1.TS); err != nil {
		t.Fatalf("invalid RFC3339 timestamp %q: %v", m1.TS, err)
	}

	m2, err := bsq.AppendFleetMessage("Alpha", "BS-PM-Alpha", "FD-Core", "implement PR 1")
	if err != nil {
		t.Fatalf("AppendFleetMessage #2: %v", err)
	}
	if m2.Seq != 2 {
		t.Fatalf("expected seq 2, got %d", m2.Seq)
	}

	m3, err := bsq.AppendFleetMessage("Alpha", "BS-PM-Alpha", "FD-Web", "update UI")
	if err != nil {
		t.Fatalf("AppendFleetMessage #3: %v", err)
	}
	if m3.Seq != 3 {
		t.Fatalf("expected seq 3, got %d", m3.Seq)
	}

	all, err := bsq.ReadFleetMessages("Alpha", 0, "")
	if err != nil {
		t.Fatalf("ReadFleetMessages all: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("expected 3 messages, got %d", len(all))
	}

	forCore, err := bsq.ReadFleetMessages("Alpha", 0, "FD-Core")
	if err != nil {
		t.Fatalf("ReadFleetMessages FD-Core: %v", err)
	}
	if len(forCore) != 2 || forCore[0].Seq != 1 || forCore[1].Seq != 2 {
		t.Fatalf("expected seqs [1, 2] for FD-Core, got %+v", forCore)
	}

	since1, err := bsq.ReadFleetMessages("Alpha", 1, "")
	if err != nil {
		t.Fatalf("ReadFleetMessages since 1: %v", err)
	}
	if len(since1) != 2 || since1[0].Seq != 2 || since1[1].Seq != 3 {
		t.Fatalf("expected seqs [2, 3], got %+v", since1)
	}
}

func TestFleetBoardConcurrentAppend(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	const workers = 12
	var wg sync.WaitGroup
	wg.Add(workers)
	errs := make(chan error, workers)

	for i := 0; i < workers; i++ {
		i := i
		go func() {
			defer wg.Done()
			_, err := bsq.AppendFleetMessage("Alpha", fmt.Sprintf("FD-%d", i), "@all", fmt.Sprintf("msg-%d", i))
			if err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent bsq.AppendFleetMessage error: %v", err)
	}

	msgs, err := bsq.ReadFleetMessages("Alpha", 0, "")
	if err != nil {
		t.Fatalf("ReadFleetMessages: %v", err)
	}
	if len(msgs) != workers {
		t.Fatalf("expected %d messages, got %d", workers, len(msgs))
	}
	for i, m := range msgs {
		if m.Seq != int64(i+1) {
			t.Fatalf("expected monotonic seq %d at index %d, got %d", i+1, i, m.Seq)
		}
	}
}

func TestFleetBoardUnreadAndCursor(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	_, _ = bsq.AppendFleetMessage("Alpha", "BS-PM-Alpha", "FD-Core", "for core 1")
	_, _ = bsq.AppendFleetMessage("Alpha", "BS-PM-Alpha", "FD-Web", "for web 1")
	_, _ = bsq.AppendFleetMessage("Alpha", "BS-PM-Alpha", "@all", "for everyone")

	// Peek without advancing cursor.
	unread, err := bsq.ReadUnreadFleetMessages("Alpha", "FD-Core", false)
	if err != nil {
		t.Fatalf("ReadUnreadFleetMessages markRead=false: %v", err)
	}
	if len(unread) != 2 || unread[0].Seq != 1 || unread[1].Seq != 3 {
		t.Fatalf("expected seqs [1, 3], got %+v", unread)
	}

	// Still unread on second read with markRead=true.
	unread, err = bsq.ReadUnreadFleetMessages("Alpha", "FD-Core", true)
	if err != nil {
		t.Fatalf("ReadUnreadFleetMessages markRead=true: %v", err)
	}
	if len(unread) != 2 {
		t.Fatalf("expected 2 unread messages, got %d", len(unread))
	}

	// Now FD-Core has 0 unread.
	unread, err = bsq.ReadUnreadFleetMessages("Alpha", "FD-Core", true)
	if err != nil {
		t.Fatalf("ReadUnreadFleetMessages after mark: %v", err)
	}
	if len(unread) != 0 {
		t.Fatalf("expected 0 unread messages, got %d", len(unread))
	}

	// FD-Web has its own independent cursor and still sees seq 2 & 3.
	webUnread, err := bsq.ReadUnreadFleetMessages("Alpha", "FD-Web", true)
	if err != nil {
		t.Fatalf("ReadUnreadFleetMessages FD-Web: %v", err)
	}
	if len(webUnread) != 2 || webUnread[0].Seq != 2 || webUnread[1].Seq != 3 {
		t.Fatalf("expected seqs [2, 3] for FD-Web, got %+v", webUnread)
	}
}

func TestRenderFleetBoard_WidthAware(t *testing.T) {
	t.Parallel()
	empty := stripTerminalEscapesForTest(RenderFleetBoard("Alpha", nil, 80))
	if !strings.Contains(empty, "FLEET BOARD — Alpha") || !strings.Contains(empty, "(no messages on board yet)") {
		t.Fatalf("unexpected empty board output:\n%s", empty)
	}

	longText := "Please implement the shared project fleet board with file-locked atomic appends and hook-based delivery without clobbering the user prompt."
	msgs := []bsq.FleetBoardMessage{
		{
			Seq:     1,
			TS:      "2026-12-09T23:00:00Z",
			Project: "Alpha",
			From:    "BS-PM-Alpha",
			To:      "FD-Core",
			Text:    longText,
		},
	}

	rendered := stripTerminalEscapesForTest(RenderFleetBoard("Alpha", msgs, 50))
	for _, line := range strings.Split(strings.TrimRight(rendered, "\n"), "\n") {
		if len([]rune(line)) > 50 {
			t.Errorf("line exceeds width 50 (%d chars): %q", len([]rune(line)), line)
		}
	}
	if !strings.Contains(rendered, "#1") || !strings.Contains(rendered, "BS-PM-Alpha") || !strings.Contains(rendered, "FD-Core") {
		t.Fatalf("rendered board missing expected metadata:\n%s", rendered)
	}
}

func TestRunFleetBoard_OneShotAndView(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	_, err := bsq.AppendFleetMessageInDir(stateDir, "Alpha", "BS-PM-Alpha", "FD-Core", "hello board")
	if err != nil {
		t.Fatalf("bsq.AppendFleetMessageInDir: %v", err)
	}

	var out bytes.Buffer
	if err := RunFleetBoard(FleetBoardOptions{
		Project:  "Alpha",
		StateDir: stateDir,
		Width:    80,
		Out:      &out,
	}); err != nil {
		t.Fatalf("RunFleetBoard one-shot: %v", err)
	}
	plain := stripTerminalEscapesForTest(out.String())
	if !strings.Contains(plain, "hello board") {
		t.Fatalf("expected message in one-shot output:\n%s", plain)
	}

	// Interactive view: press 'r' to refresh then 'q' to quit.
	out.Reset()
	if err := RunFleetBoard(FleetBoardOptions{
		Project:  "Alpha",
		StateDir: stateDir,
		Width:    80,
		View:     true,
		In:       strings.NewReader("rq"),
		Out:      &out,
	}); err != nil {
		t.Fatalf("RunFleetBoard view: %v", err)
	}
	viewPlain := stripTerminalEscapesForTest(out.String())
	if !strings.Contains(viewPlain, "[r] refresh") || !strings.Contains(viewPlain, "Refreshed") {
		t.Fatalf("expected interactive refresh status in view output:\n%s", viewPlain)
	}
}

func TestRunFleetBoardDrawer(t *testing.T) {
	t.Parallel()
	var calls []string
	var lastNewLayer bsq.RexNewLayerRequest
	layerOpen := false
	layerState := "normal"

	runner := func(session, method string, payload []byte) ([]byte, error) {
		calls = append(calls, method)
		switch method {
		case "session.view":
			layers := []map[string]any{}
			if layerOpen {
				layers = append(layers, map[string]any{
					"layer_id": "l:board",
					"kind":     "floating",
					"state":    layerState,
					"blocks":   []map[string]any{{"label": "board:Alpha"}},
				})
			}
			return json.Marshal(map[string]any{
				"session_id":       "s:1",
				"active_window_id": "w:1",
				"windows": []map[string]any{
					{
						"window_id": "w:1",
						"layers":    layers,
					},
				},
			})
		case "session.new_layer":
			if err := json.Unmarshal(payload, &lastNewLayer); err != nil {
				t.Fatalf("unmarshal new_layer: %v", err)
			}
			layerOpen = true
			return []byte(`{"layer_id":"l:board"}`), nil
		case "session.set_layer_state":
			var req struct {
				State string `json:"state"`
			}
			_ = json.Unmarshal(payload, &req)
			layerState = req.State
			return []byte(`{}`), nil
		case "session.close_layer":
			layerOpen = false
			return []byte(`{}`), nil
		default:
			return nil, fmt.Errorf("unexpected method %s", method)
		}
	}

	var out bytes.Buffer
	// 1. Open drawer
	if err := RunFleetBoard(FleetBoardOptions{
		Project: "Alpha",
		Session: "FD-Core",
		Drawer:  true,
		SelfBin: "/usr/local/bin/bsq",
		Runner:  runner,
		Out:     &out,
	}); err != nil {
		t.Fatalf("open drawer: %v", err)
	}
	if !strings.Contains(out.String(), "Opened floating fleet board drawer l:board (board:Alpha)") {
		t.Fatalf("unexpected open output: %s", out.String())
	}
	if lastNewLayer.Layout.Block == nil || lastNewLayer.Layout.Block.Label != "board:Alpha" {
		t.Fatalf("unexpected block spec: %+v", lastNewLayer.Layout.Block)
	}

	// 2. Toggle -> minimise
	out.Reset()
	if err := RunFleetBoard(FleetBoardOptions{
		Project: "Alpha",
		Session: "FD-Core",
		Drawer:  true,
		Runner:  runner,
		Out:     &out,
	}); err != nil {
		t.Fatalf("minimise drawer: %v", err)
	}
	if !strings.Contains(out.String(), "Minimised floating fleet board drawer l:board") {
		t.Fatalf("unexpected minimise output: %s", out.String())
	}

	// 3. Close
	out.Reset()
	if err := RunFleetBoard(FleetBoardOptions{
		Project: "Alpha",
		Session: "FD-Core",
		Close:   true,
		Runner:  runner,
		Out:     &out,
	}); err != nil {
		t.Fatalf("close drawer: %v", err)
	}
	if !strings.Contains(out.String(), "Closed floating fleet board drawer l:board") {
		t.Fatalf("unexpected close output: %s", out.String())
	}
}

func TestIngestFleetMessageIdempotentAndAck(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	// AppendFleetMessage generates a 16-byte hex MsgID (32 chars) and OriginHost "local".
	m1, err := bsq.AppendFleetMessageInDir(dir, "Alpha", "BS-PM-Alpha", "FD-Core", "first message")
	if err != nil {
		t.Fatalf("bsq.AppendFleetMessageInDir: %v", err)
	}
	if len(m1.MsgID) != 32 {
		t.Fatalf("expected 32-char hex MsgID, got %q (len=%d)", m1.MsgID, len(m1.MsgID))
	}
	if m1.OriginHost != "local" {
		t.Fatalf("expected OriginHost=local, got %q", m1.OriginHost)
	}

	// Ingest a replicated message twice with the same MsgID.
	replicated := bsq.FleetBoardMessage{
		MsgID:      "deadbeef0123456789abcdef01234567",
		OriginHost: "hobby-pi",
		TS:         "2026-12-10T03:00:00Z",
		Project:    "Alpha",
		From:       "FD-Core",
		To:         "BS-PM-Alpha",
		Text:       "[done] PR #42 merged",
	}
	ack1, err := bsq.IngestFleetMessageInDir(dir, replicated)
	if err != nil {
		t.Fatalf("first IngestFleetMessageInDir: %v", err)
	}
	if ack1.AckedSeq != 2 || ack1.MsgID != replicated.MsgID || ack1.AckedAt == "" {
		t.Fatalf("unexpected first ack: %+v", ack1)
	}

	ack2, err := bsq.IngestFleetMessageInDir(dir, replicated)
	if err != nil {
		t.Fatalf("duplicate IngestFleetMessageInDir: %v", err)
	}
	if ack2.AckedSeq != ack1.AckedSeq || ack2.MsgID != ack1.MsgID {
		t.Fatalf("duplicate ingest must return same AckedSeq/MsgID: got %+v, want %+v", ack2, ack1)
	}

	msgs, err := bsq.ReadFleetMessagesInDir(dir, "Alpha", 0, "")
	if err != nil {
		t.Fatalf("bsq.ReadFleetMessagesInDir: %v", err)
	}
	if len(msgs) != 2 {
		t.Fatalf("expected 2 messages (no duplicate), got %d: %+v", len(msgs), msgs)
	}

	// Verify bsq.MarkFleetMessageAckedInDir persists AckedAt.
	if err := bsq.MarkFleetMessageAckedInDir(dir, "Alpha", m1.MsgID, "2026-12-10T03:01:00Z"); err != nil {
		t.Fatalf("bsq.MarkFleetMessageAckedInDir: %v", err)
	}
	msgs, err = bsq.ReadFleetMessagesInDir(dir, "Alpha", 0, "")
	if err != nil {
		t.Fatalf("bsq.ReadFleetMessagesInDir after ack update: %v", err)
	}
	if msgs[0].AckedAt != "2026-12-10T03:01:00Z" {
		t.Fatalf("expected AckedAt persisted on seq 1, got %+v", msgs[0])
	}
}

func TestRunFleetBoard_IngestJSON(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	payload := `{"msg_id":"00112233445566778899aabbccddeeff","origin_host":"mac-mini","project":"Alpha","from":"BS-PM-Alpha","to":"FD-Worker","text":"[dispatch] wave 1"}`

	var out bytes.Buffer
	if err := RunFleetBoard(FleetBoardOptions{
		IngestJSON: true,
		StateDir:   stateDir,
		In:         strings.NewReader(payload),
		Out:        &out,
	}); err != nil {
		t.Fatalf("RunFleetBoard --ingest-json: %v", err)
	}

	var ack bsq.FleetBoardAck
	if err := json.Unmarshal(out.Bytes(), &ack); err != nil {
		t.Fatalf("unmarshal ack JSON %q: %v", out.String(), err)
	}
	if ack.AckedSeq != 1 || ack.MsgID != "00112233445566778899aabbccddeeff" {
		t.Fatalf("unexpected ack: %+v", ack)
	}

	// Re-ingest same JSON -> idempotent seq 1.
	out.Reset()
	if err := RunFleetBoard(FleetBoardOptions{
		IngestJSON: true,
		StateDir:   stateDir,
		In:         strings.NewReader(payload),
		Out:        &out,
	}); err != nil {
		t.Fatalf("duplicate RunFleetBoard --ingest-json: %v", err)
	}
	var ackDup bsq.FleetBoardAck
	if err := json.Unmarshal(out.Bytes(), &ackDup); err != nil {
		t.Fatalf("unmarshal dup ack JSON: %v", err)
	}
	if ackDup.AckedSeq != 1 || ackDup.MsgID != ack.MsgID {
		t.Fatalf("expected idempotent ack seq 1, got %+v", ackDup)
	}
}

func TestReadUnreadFleetMessages_MixedPMCompatibility(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, err := bsq.AppendFleetMessageInDir(dir, "Alpha", "BS-Core", "BS-PM-Alpha", "[done] PR #1"); err != nil {
		t.Fatal(err)
	}
	if _, err := bsq.AppendFleetMessageInDir(dir, "Alpha", "FD-Web", "BS-PM-Alpha", "[done] PR #2"); err != nil {
		t.Fatal(err)
	}
	if _, err := bsq.AppendFleetMessageInDir(dir, "Alpha", "BS-PM-Alpha", "BS-Core", "[dispatch] PR #3"); err != nil {
		t.Fatal(err)
	}

	pmMsgs, err := bsq.ReadUnreadFleetMessagesInDir(dir, "Alpha", "BS-PM-Alpha", false)
	if err != nil {
		t.Fatalf("bsq.ReadUnreadFleetMessagesInDir(BS-PM-Alpha): %v", err)
	}
	if len(pmMsgs) != 2 {
		t.Fatalf("expected 2 PM messages (BS-PM-Alpha + BS-PM-Alpha), got %d: %+v", len(pmMsgs), pmMsgs)
	}

	coreMsgs, err := bsq.ReadUnreadFleetMessagesInDir(dir, "Alpha", "BS-Core", false)
	if err != nil {
		t.Fatalf("bsq.ReadUnreadFleetMessagesInDir(BS-Core): %v", err)
	}
	if len(coreMsgs) != 1 || coreMsgs[0].To != "BS-Core" {
		t.Fatalf("expected 1 message for BS-Core, got %+v", coreMsgs)
	}
}

func TestFleetBoard_ENOENTvsPermissionError(t *testing.T) {
	t.Parallel()
	// ENOENT on board and cursor returns empty slice cleanly.
	missingDir := filepath.Join(t.TempDir(), "missing-boards")
	msgs, err := bsq.ReadFleetMessagesInDir(missingDir, "demo", 0, "")
	if err != nil {
		t.Fatalf("bsq.ReadFleetMessagesInDir(ENOENT) error = %v, want nil", err)
	}
	if len(msgs) != 0 {
		t.Fatalf("bsq.ReadFleetMessagesInDir(ENOENT) len = %d, want 0", len(msgs))
	}
	unread, err := bsq.ReadUnreadFleetMessagesInDir(missingDir, "demo", "BS-core", false)
	if err != nil {
		t.Fatalf("bsq.ReadUnreadFleetMessagesInDir(ENOENT) error = %v, want nil", err)
	}
	if len(unread) != 0 {
		t.Fatalf("bsq.ReadUnreadFleetMessagesInDir(ENOENT) len = %d, want 0", len(unread))
	}

	if os.Geteuid() == 0 {
		t.Skip("skipping chmod 000 test as root (#281)")
	}

	// Unreadable board file returns permission error instead of empty slice.
	boardsDir := t.TempDir()
	if _, err := bsq.AppendFleetMessageInDir(boardsDir, "demo", "BS-PM-demo", "BS-core", "hi"); err != nil {
		t.Fatalf("bsq.AppendFleetMessageInDir: %v", err)
	}
	boardPath := bsq.FleetBoardPath(boardsDir, "demo")
	if err := os.Chmod(boardPath, 0o000); err != nil {
		t.Fatalf("chmod board 000: %v", err)
	}
	defer os.Chmod(boardPath, 0o644)

	if _, err := bsq.ReadFleetMessagesInDir(boardsDir, "demo", 0, ""); err == nil || !bsq.IsPermissionError(err) {
		t.Fatalf("bsq.ReadFleetMessagesInDir(EACCES) = %v, want permission error", err)
	}
	if _, err := bsq.ReadUnreadFleetMessagesInDir(boardsDir, "demo", "BS-core", false); err == nil || !bsq.IsPermissionError(err) {
		t.Fatalf("bsq.ReadUnreadFleetMessagesInDir(EACCES) = %v, want permission error", err)
	}
	var out strings.Builder
	if err := RunFleetBoard(FleetBoardOptions{
		Project:  "demo",
		StateDir: boardsDir,
		Out:      &out,
	}); err == nil || !bsq.IsPermissionError(err) {
		t.Fatalf("RunFleetBoard(EACCES) = %v, want permission error", err)
	}
}

func TestFormatFleetUnreadHookMessage_UsesBorderSquirrelBanner(t *testing.T) {
	t.Parallel()
	got := FormatFleetUnreadHookMessage("Alpha", []bsq.FleetBoardMessage{
		{Seq: 1, From: "BS-PM-Alpha", To: "BS-Core", Text: "check status"},
	})
	if !strings.HasPrefix(got, "[BorderSquirrel Fleet Board — Alpha unread messages]\n") {
		t.Fatalf("unexpected banner in %q", got)
	}
	if strings.Contains(got, "FlightDeck") {
		t.Fatalf("must not contain legacy FlightDeck banner: %q", got)
	}
}
