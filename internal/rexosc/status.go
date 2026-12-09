// Package rexosc formats Rex OSC 7501 hierarchical program status sequences.
package rexosc

import (
	"encoding/base64"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	oscPrefix = "\033]7501;"
	oscSuffix = "\033\\"

	maxIDSegmentBytes = 32
	maxIDTotalBytes   = 128
	maxIDSegments     = 8
	maxAppBytes       = 32
	maxTitleBytes     = 192
	maxMsgBytes       = 2048
	maxSequenceBytes  = 4096
)

// StatusRecord represents a single OSC 7501 status update.
type StatusRecord struct {
	State    string
	ID       string
	Kind     string
	App      string
	Title    string
	Msg      string
	Progress *int
}

func isValidState(s string) bool {
	switch s {
	case "idle", "working", "done", "blocked", "error", "clear":
		return true
	default:
		return false
	}
}

func isValidKind(k string) bool {
	switch k {
	case "permission", "question", "auth":
		return true
	default:
		return false
	}
}

func isValidTokenChar(b byte) bool {
	return (b >= 'A' && b <= 'Z') ||
		(b >= 'a' && b <= 'z') ||
		(b >= '0' && b <= '9') ||
		b == '_' || b == '.' || b == '+' || b == '-'
}

func sanitiseToken(raw string, maxBytes int) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || maxBytes <= 0 {
		return ""
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	for i := 0; i < len(trimmed) && b.Len() < maxBytes; i++ {
		c := trimmed[i]
		if isValidTokenChar(c) {
			b.WriteByte(c)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

// SanitiseIDSegment converts an arbitrary worker or agent name into a valid
// OSC 7501 ID segment ([A-Za-z0-9_.+-]{1,32}), falling back to "worker".
func SanitiseIDSegment(raw string) string {
	s := sanitiseToken(raw, maxIDSegmentBytes)
	if s == "" {
		return "worker"
	}
	return s
}

func sanitiseID(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	parts := strings.Split(trimmed, "/")
	var segs []string
	totalLen := 0
	for _, p := range parts {
		if strings.TrimSpace(p) == "" {
			continue
		}
		seg := SanitiseIDSegment(p)
		extra := len(seg)
		if len(segs) > 0 {
			extra++ // '/' separator
		}
		if len(segs) >= maxIDSegments || totalLen+extra > maxIDTotalBytes {
			break
		}
		segs = append(segs, seg)
		totalLen += extra
	}
	return strings.Join(segs, "/")
}

// SanitiseSingleLine strips control characters (replacing them with spaces),
// collapses whitespace, and truncates safely on a UTF-8 rune boundary.
func SanitiseSingleLine(raw string, maxBytes int) string {
	if maxBytes <= 0 || raw == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if r <= 0x1F || r == 0x7F || (r >= 0x80 && r <= 0x9F) {
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
	}
	collapsed := strings.Join(strings.Fields(b.String()), " ")
	if collapsed == "" {
		return ""
	}
	return truncateUTF8(collapsed, maxBytes)
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// FormatClear formats an OSC 7501 clear sequence. An empty id clears all records.
func FormatClear(id string) string {
	sid := sanitiseID(id)
	if sid == "" {
		return oscPrefix + "state=clear" + oscSuffix
	}
	return oscPrefix + "state=clear:id=" + sid + oscSuffix
}

// FormatStatus formats a StatusRecord as an OSC 7501 escape sequence.
// Returns "" if r.State is not a valid OSC 7501 state.
func FormatStatus(r StatusRecord) string {
	if !isValidState(r.State) {
		return ""
	}
	if r.State == "clear" {
		return FormatClear(r.ID)
	}

	var basePairs []string
	basePairs = append(basePairs, "state="+r.State)

	if sid := sanitiseID(r.ID); sid != "" {
		basePairs = append(basePairs, "id="+sid)
	}
	if r.State == "blocked" && isValidKind(r.Kind) {
		basePairs = append(basePairs, "kind="+r.Kind)
	}
	if app := sanitiseToken(r.App, maxAppBytes); app != "" {
		basePairs = append(basePairs, "app="+app)
	}
	if r.Progress != nil && *r.Progress >= 0 && *r.Progress <= 100 {
		basePairs = append(basePairs, fmt.Sprintf("progress=%d", *r.Progress))
	}
	if title := SanitiseSingleLine(r.Title, maxTitleBytes); title != "" {
		basePairs = append(basePairs, "title="+base64.StdEncoding.EncodeToString([]byte(title)))
	}

	msg := SanitiseSingleLine(r.Msg, maxMsgBytes)
	seq := assembleSequence(basePairs, msg)
	if len(seq) <= maxSequenceBytes {
		return seq
	}

	// Trim msg to fit within the 4096-byte whole-sequence limit.
	baseLen := len(oscPrefix) + len(strings.Join(basePairs, ":")) + len(":msg=") + len(oscSuffix)
	if baseLen >= maxSequenceBytes {
		return assembleSequence(basePairs, "")
	}
	availEncoded := maxSequenceBytes - baseLen
	maxDecoded := (availEncoded / 4) * 3
	if maxDecoded <= 0 {
		return assembleSequence(basePairs, "")
	}
	return assembleSequence(basePairs, truncateUTF8(msg, maxDecoded))
}

func assembleSequence(basePairs []string, msg string) string {
	pairs := make([]string, len(basePairs), len(basePairs)+1)
	copy(pairs, basePairs)
	if msg != "" {
		pairs = append(pairs, "msg="+base64.StdEncoding.EncodeToString([]byte(msg)))
	}
	return oscPrefix + strings.Join(pairs, ":") + oscSuffix
}
