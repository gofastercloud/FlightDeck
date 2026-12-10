package runtime

import (
	"encoding/base64"
	"strconv"
	"strings"
	"sync"

	"github.com/gofastercloud/bordersquirrel/internal/rexosc"
)

const (
	// DefaultRingBufferBytes is the default capacity (64 KiB) of the ANSI-stripped
	// terminal output ring buffer.
	DefaultRingBufferBytes = 64 * 1024

	maxOSCSequenceBytes = 8192
	maxCSISequenceBytes = 256
)

// OSC7577Record represents a parsed OSC 7577 Program Resume record.
type OSC7577Record struct {
	PID      int
	UnixTime int64
	Argv     []string
	Cwd      string
	Clear    bool
	MAC      string
	Raw      string
}

// RingBuffer is a thread-safe fixed-capacity byte ring buffer.
type RingBuffer struct {
	mu   sync.Mutex
	buf  []byte
	head int
	size int
}

// NewRingBuffer constructs a RingBuffer with capacity bytes (defaulting to
// DefaultRingBufferBytes when capacity <= 0).
func NewRingBuffer(capacity int) *RingBuffer {
	if capacity <= 0 {
		capacity = DefaultRingBufferBytes
	}
	return &RingBuffer{
		buf: make([]byte, capacity),
	}
}

// Write appends p to the ring buffer, overwriting the oldest bytes when full.
func (r *RingBuffer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	capBytes := len(r.buf)
	if len(p) >= capBytes {
		copy(r.buf, p[len(p)-capBytes:])
		r.head = 0
		r.size = capBytes
		return len(p), nil
	}

	for _, b := range p {
		writeIdx := (r.head + r.size) % capBytes
		r.buf[writeIdx] = b
		if r.size < capBytes {
			r.size++
		} else {
			r.head = (r.head + 1) % capBytes
		}
	}
	return len(p), nil
}

// String returns the current ring buffer contents in chronological order.
func (r *RingBuffer) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.size == 0 {
		return ""
	}
	out := make([]byte, r.size)
	capBytes := len(r.buf)
	first := capBytes - r.head
	if first > r.size {
		first = r.size
	}
	copy(out, r.buf[r.head:r.head+first])
	if first < r.size {
		copy(out[first:], r.buf[:r.size-first])
	}
	return string(out)
}

// TailLines returns the last n lines from the ring buffer.
func (r *RingBuffer) TailLines(n int) string {
	return tailLines(r.String(), n)
}

func tailLines(text string, n int) string {
	if n <= 0 || text == "" {
		return ""
	}
	normalised := strings.ReplaceAll(text, "\r\n", "\n")
	normalised = strings.ReplaceAll(normalised, "\r", "\n")
	lines := strings.Split(normalised, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return ""
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

type tapState int

const (
	stateGround tapState = iota
	stateEsc
	stateCSI
	stateOSC
	stateOSCEsc
	stateSTString
	stateSTEsc
)

// OSCTap intercepts OSC 7501 and OSC 7577 escape sequences from a terminal byte
// stream, replies to feature-detection queries, tracks live ProgramStatus, and
// writes ANSI-stripped text into a bounded RingBuffer.
type OSCTap struct {
	mu       sync.Mutex
	state    tapState
	oscBuf   []byte
	csiBuf   []byte
	ring     *RingBuffer
	status   ProgramStatus
	onStatus func(rexosc.StatusRecord)
	onResume func(OSC7577Record)
	onReply  func([]byte)
}

// NewOSCTap creates an OSCTap with a RingBuffer of ringBytes (defaulting to 64 KiB).
func NewOSCTap(
	ringBytes int,
	onStatus func(rexosc.StatusRecord),
	onResume func(OSC7577Record),
	onReply func([]byte),
) *OSCTap {
	return &OSCTap{
		ring:     NewRingBuffer(ringBytes),
		onStatus: onStatus,
		onResume: onResume,
		onReply:  onReply,
	}
}

// Status returns the latest OSC 7501 ProgramStatus observed on the stream.
func (t *OSCTap) Status() ProgramStatus {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.status
}

// TailLines returns the last n ANSI-stripped lines from the tap's ring buffer.
func (t *OSCTap) TailLines(n int) string {
	return t.ring.TailLines(n)
}

// String returns all ANSI-stripped text currently retained in the ring buffer.
func (t *OSCTap) String() string {
	return t.ring.String()
}

// Write processes a chunk of raw PTY output, handling escape sequences split
// arbitrarily across Write boundaries.
func (t *OSCTap) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	var plain []byte
	var statusEvents []rexosc.StatusRecord
	var resumeEvents []OSC7577Record
	var replies [][]byte

	t.mu.Lock()
	for _, b := range p {
		switch t.state {
		case stateGround:
			if b == 0x1b {
				t.state = stateEsc
			} else {
				plain = append(plain, b)
			}

		case stateEsc:
			switch b {
			case ']':
				t.state = stateOSC
				t.oscBuf = t.oscBuf[:0]
			case '[':
				t.state = stateCSI
				t.csiBuf = t.csiBuf[:0]
			case 'P', 'X', '^', '_':
				t.state = stateSTString
			default:
				t.state = stateGround
			}

		case stateCSI:
			if b == 0x1b {
				t.csiBuf = t.csiBuf[:0]
				t.state = stateEsc
			} else if b >= 0x40 && b <= 0x7e {
				if b == 'c' && (len(t.csiBuf) == 0 || string(t.csiBuf) == "0") {
					replies = append(replies, []byte("\x1b[?1;2c"))
				}
				t.csiBuf = t.csiBuf[:0]
				t.state = stateGround
			} else if len(t.csiBuf) < maxCSISequenceBytes {
				t.csiBuf = append(t.csiBuf, b)
			}

		case stateOSC:
			switch b {
			case 0x07:
				if st, res, rep := t.parseOSC(string(t.oscBuf)); rep != nil {
					replies = append(replies, rep)
				} else if st != nil {
					t.applyStatusLocked(*st)
					statusEvents = append(statusEvents, *st)
				} else if res != nil {
					resumeEvents = append(resumeEvents, *res)
				}
				t.oscBuf = t.oscBuf[:0]
				t.state = stateGround
			case 0x1b:
				t.state = stateOSCEsc
			default:
				if len(t.oscBuf) < maxOSCSequenceBytes {
					t.oscBuf = append(t.oscBuf, b)
				}
			}

		case stateOSCEsc:
			if b == '\\' {
				if st, res, rep := t.parseOSC(string(t.oscBuf)); rep != nil {
					replies = append(replies, rep)
				} else if st != nil {
					t.applyStatusLocked(*st)
					statusEvents = append(statusEvents, *st)
				} else if res != nil {
					resumeEvents = append(resumeEvents, *res)
				}
				t.oscBuf = t.oscBuf[:0]
				t.state = stateGround
			} else {
				// Unterminated OSC interrupted by a new ESC sequence.
				t.oscBuf = t.oscBuf[:0]
				switch b {
				case ']':
					t.state = stateOSC
				case '[':
					t.state = stateCSI
					t.csiBuf = t.csiBuf[:0]
				case 'P', 'X', '^', '_':
					t.state = stateSTString
				case 0x1b:
					t.state = stateEsc
				default:
					t.state = stateGround
				}
			}

		case stateSTString:
			if b == 0x07 {
				t.state = stateGround
			} else if b == 0x1b {
				t.state = stateSTEsc
			}

		case stateSTEsc:
			if b == '\\' {
				t.state = stateGround
			} else if b == 0x1b {
				t.state = stateSTEsc
			} else {
				t.state = stateSTString
			}
		}
	}
	t.mu.Unlock()

	if len(plain) > 0 {
		_, _ = t.ring.Write(plain)
	}
	if t.onReply != nil {
		for _, rep := range replies {
			t.onReply(rep)
		}
	}
	if t.onStatus != nil {
		for _, st := range statusEvents {
			t.onStatus(st)
		}
	}
	if t.onResume != nil {
		for _, res := range resumeEvents {
			t.onResume(res)
		}
	}
	return len(p), nil
}

func (t *OSCTap) applyStatusLocked(rec rexosc.StatusRecord) {
	switch rec.State {
	case "idle":
		t.status = StatusIdle
	case "working":
		t.status = StatusWorking
	case "blocked":
		t.status = StatusBlocked
	case "done":
		t.status = StatusDone
	case "error":
		t.status = StatusError
	case "clear":
		t.status = StatusUnknown
	}
}

func (t *OSCTap) parseOSC(raw string) (*rexosc.StatusRecord, *OSC7577Record, []byte) {
	if strings.HasPrefix(raw, "7501;") {
		payload := strings.TrimPrefix(raw, "7501;")
		if payload == "?" {
			return nil, nil, []byte("\x1b]7501;ok\x1b\\")
		}
		if rec, ok := parseOSC7501(payload); ok {
			return &rec, nil, nil
		}
		return nil, nil, nil
	}
	if strings.HasPrefix(raw, "7577;") {
		payload := strings.TrimPrefix(raw, "7577;")
		if payload == "?" {
			return nil, nil, []byte("\x1b]7577;ok\x1b\\")
		}
		if rec, ok := parseOSC7577(payload); ok {
			return nil, &rec, nil
		}
		return nil, nil, nil
	}
	return nil, nil, nil
}

func parseOSC7501(payload string) (rexosc.StatusRecord, bool) {
	if payload == "" {
		return rexosc.StatusRecord{}, false
	}
	var rec rexosc.StatusRecord
	for _, part := range strings.Split(payload, ":") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		switch k {
		case "state":
			rec.State = v
		case "id":
			rec.ID = v
		case "kind":
			rec.Kind = v
		case "app":
			rec.App = v
		case "progress":
			if n, err := strconv.Atoi(v); err == nil && n >= 0 && n <= 100 {
				p := n
				rec.Progress = &p
			}
		case "title":
			if dec, err := base64.StdEncoding.DecodeString(v); err == nil {
				rec.Title = string(dec)
			} else {
				rec.Title = v
			}
		case "msg":
			if dec, err := base64.StdEncoding.DecodeString(v); err == nil {
				rec.Msg = string(dec)
			} else {
				rec.Msg = v
			}
		}
	}
	switch rec.State {
	case "idle", "working", "blocked", "done", "error", "clear":
		return rec, true
	default:
		return rexosc.StatusRecord{}, false
	}
}

func parseOSC7577(payload string) (OSC7577Record, bool) {
	if payload == "" {
		return OSC7577Record{}, false
	}
	rec := OSC7577Record{Raw: payload}
	for _, part := range strings.Split(payload, ":") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		switch k {
		case "pid":
			if n, err := strconv.Atoi(v); err == nil {
				rec.PID = n
			}
		case "time":
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				rec.UnixTime = n
			}
		case "clear":
			rec.Clear = v == "1" || strings.EqualFold(v, "true")
		case "cwd":
			if dec, err := base64.StdEncoding.DecodeString(v); err == nil {
				rec.Cwd = string(dec)
			} else {
				rec.Cwd = v
			}
		case "argv":
			for _, enc := range strings.Split(v, ",") {
				if enc == "" {
					continue
				}
				if dec, err := base64.StdEncoding.DecodeString(enc); err == nil {
					rec.Argv = append(rec.Argv, string(dec))
				} else {
					rec.Argv = append(rec.Argv, enc)
				}
			}
		case "mac":
			rec.MAC = v
		}
	}
	if rec.PID <= 0 {
		return OSC7577Record{}, false
	}
	return rec, true
}
