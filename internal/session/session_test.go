package session

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

func TestDeriveSessionName(t *testing.T) {
	t.Parallel()
	if got := DeriveSessionName("", "/home/pi/Code/FlightDeck", []string{"gofastercloud/FlightDeck"}); got != "BS-FlightDeck" {
		t.Fatalf("got %q, want BS-FlightDeck", got)
	}
	if got := DeriveSessionName("custom-fd", "/tmp/foo", nil); got != "custom-fd" {
		t.Fatalf("got %q, want custom-fd", got)
	}
	if got := DeriveSessionName("", "/tmp/my-app", nil); got != "BS-my-app" {
		t.Fatalf("got %q, want BS-my-app", got)
	}
}

func TestEnsureCosRules(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	path, err := EnsureCosRules(home)
	if err != nil {
		t.Fatalf("EnsureCosRules failed: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("missing bsq-cos.md: %v", err)
	}
	content := string(data)
	for _, want := range []string{
		"Hard Boundary: No Hands on Keyboard",
		`"cto"`,
		"swarm kill cto",
		"cto-2",
		"qa-builder",
		"<~500",
		"one focused PR",
		"exact owned files",
		"interface signatures",
		"exact verification command",
		"explicit exclusions",
		".github/workflows",
		"go vet ./... && go test -race -count=1 ./...",
		"Approved by CTO",
		"BSQ_MERGE_POLICY",
		"4-line Escalation Card",
		"Why this needs your approval",
		"Blast radius",
		"Verification status",
		"Decision needed & CTO recommendation",
		"[escalate]",
		"[approval]",
		"[resolved]",
		"[approved]",
		"[done]",
		"15 minutes",
		"[status]",
		"epic: <short-name>",
		"status: on_track | at_risk | blocked",
		"active: [<worker>: <task>]",
		"done: [<PR# or milestone>]",
		"next: <next concrete step>",
		"risks: [<blocker/drift or none>]",
		"no idle heartbeat spam",
		"Lean CI & local",
		"pre-push",
		"core.hooksPath",
		"lightweight",
		"cannot afford to fail",
		"--delete-branch",
		"ARM64",
		"## Project PM Reporting (`BSQ_PROJECT`)",
		"BS-PM-$BSQ_PROJECT",
		"bsq fleet send --project $BSQ_PROJECT BS-PM-$BSQ_PROJECT",
		"[blocked]",
		"Never finish a PM-dispatched task silently",
		".githooks/pre-push",
		"Lean-CTO & Adversarial Reviewer (Critic)",
		"architecture, worker recruitment/briefing, and final approval/merge ONLY",
		"zero-context Critics",
		`workspace: "inherit"`,
		"gh pr diff",
		"6-axis Critic Review Rubric",
		"BLOCKING",
		"ADVISORY",
		".bsq/critic-rubric.md",
		"BSQ_CRITIC_RUBRIC",
	} {
		if !strings.Contains(content, want) {
			t.Fatalf("expected %q in bsq-cos.md:\n%s", want, content)
		}
	}
}

func TestRunUpInvalidMergePolicy(t *testing.T) {
	t.Parallel()
	err := RunUp(UpOptions{
		Backend:     bsq.BackendAgy,
		MergePolicy: "bogus",
	})
	if err == nil || !strings.Contains(err.Error(), "invalid merge policy") {
		t.Fatalf("RunUp(bogus merge policy) = %v, want invalid merge policy error", err)
	}
}

func TestResolvePMSessionHelpers(t *testing.T) {
	t.Parallel()
	onlyBSQ := []bsq.RexSessionInfo{{SessionID: "s1", Label: "BS-PM-alpha"}}
	if got := ResolveLivePMSession(onlyBSQ, "alpha"); got != "BS-PM-alpha" {
		t.Fatalf("ResolveLivePMSession = %q, want BS-PM-alpha", got)
	}
	if got := ResolveActivePMSession(onlyBSQ, "alpha"); got != "BS-PM-alpha" {
		t.Fatalf("ResolveActivePMSession = %q, want BS-PM-alpha", got)
	}

	both := []bsq.RexSessionInfo{
		{SessionID: "s1", Label: "FD-PM-alpha"},
		{SessionID: "s2", Label: "BS-PM-alpha"},
	}
	if got := ResolveLivePMSession(both, "alpha"); got != "BS-PM-alpha" {
		t.Fatalf("ResolveLivePMSession(both) = %q, want BS-PM-alpha", got)
	}
	if got := ResolveActivePMSession(nil, "alpha"); got != "BS-PM-alpha" {
		t.Fatalf("ResolveActivePMSession(none) = %q, want BS-PM-alpha", got)
	}
}

func testEnvLookup(m map[string]string) func(string) string {
	return func(k string) string {
		if m == nil {
			return ""
		}
		return m[k]
	}
}

type recordedRexCall struct {
	args []string
}

type mockRexRunner struct {
	mu      sync.Mutex
	calls   []recordedRexCall
	handler func(ctx context.Context, args []string) ([]byte, error)
}

func (m *mockRexRunner) RunRex(ctx context.Context, args []string) ([]byte, error) {
	m.mu.Lock()
	copied := slices.Clone(args)
	m.calls = append(m.calls, recordedRexCall{args: copied})
	m.mu.Unlock()

	if m.handler != nil {
		return m.handler(ctx, copied)
	}
	return nil, nil
}

type mockExitError struct {
	code int
	msg  string
}

func (e mockExitError) Error() string { return e.msg }
func (e mockExitError) ExitCode() int { return e.code }

type fakeSentMessage struct {
	host, session, block, message string
}

type fakeFleetRunner struct {
	mu          sync.Mutex
	hosts       []string
	hostsErr    error
	sessions    map[string][]bsq.RexSessionInfo
	sessionErr  map[string]error
	views       map[string]bsq.RexViewResponse
	blockMethod map[string][]byte
	captures    map[string]string
	remoteMeta  map[string]map[string]bsq.SessionMeta
	sent        []fakeSentMessage
	ingested    []bsq.FleetBoardMessage
	ingestErr   error
}

func (f *fakeFleetRunner) ListHosts() ([]string, error) { return f.hosts, f.hostsErr }
func (f *fakeFleetRunner) ListSessions(host string) ([]bsq.RexSessionInfo, error) {
	if err := f.sessionErr[host]; err != nil {
		return nil, err
	}
	return f.sessions[host], nil
}
func (f *fakeFleetRunner) SessionView(host, session string) (bsq.RexViewResponse, error) {
	if v, ok := f.views[host+"/"+session]; ok {
		return v, nil
	}
	return bsq.RexViewResponse{}, errors.New("not found")
}
func (f *fakeFleetRunner) BlockMethod(host, session, blockID, method string) ([]byte, error) {
	if data, ok := f.blockMethod[host+"/"+session+"/"+blockID+"/"+method]; ok {
		return data, nil
	}
	return nil, errors.New("not found")
}
func (f *fakeFleetRunner) CapturePane(host, session, blockLabel string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if out, ok := f.captures[host+"/"+session+"/"+blockLabel]; ok {
		return out, nil
	}
	return "", errors.New("not found")
}
func (f *fakeFleetRunner) FetchRemoteMeta(host string) (map[string]bsq.SessionMeta, error) {
	if m, ok := f.remoteMeta[host]; ok {
		return m, nil
	}
	return nil, errors.New("no remote meta")
}
func (f *fakeFleetRunner) SendToBlock(host, session, blockLabel, message string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, fakeSentMessage{host: host, session: session, block: blockLabel, message: message})
	return nil
}
func (f *fakeFleetRunner) IngestRemoteBoardMessage(host, session string, msg bsq.FleetBoardMessage) (bsq.FleetBoardAck, error) {
	f.ingested = append(f.ingested, msg)
	if f.ingestErr != nil {
		return bsq.FleetBoardAck{}, f.ingestErr
	}
	return bsq.FleetBoardAck{AckedSeq: msg.Seq, MsgID: msg.MsgID, AckedAt: "2026-12-10T00:00:00Z"}, nil
}

func generateTestRSAKeyPair(t *testing.T) (*rsa.PrivateKey, []byte, []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	pkcs1 := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	pkcs8Bytes, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal PKCS#8 key: %v", err)
	}
	pkcs8 := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8Bytes})
	return key, pkcs1, pkcs8
}

func makeTestView(sessionID string, labels map[string]string) bsq.RexViewResponse {
	var blocks []struct {
		BlockID string `json:"block_id"`
		Label   string `json:"label"`
	}
	for lbl, id := range labels {
		blocks = append(blocks, struct {
			BlockID string `json:"block_id"`
			Label   string `json:"label"`
		}{BlockID: id, Label: lbl})
	}
	return bsq.RexViewResponse{
		SessionID: sessionID,
		Windows: []struct {
			WindowID       string `json:"window_id"`
			Label          string `json:"label"`
			FocusedBlockID string `json:"focused_block_id"`
			Layers         []struct {
				LayerID string     `json:"layer_id"`
				Kind    string     `json:"kind"`
				State   string     `json:"state"`
				Bounds  [4]float64 `json:"bounds"`
				Blocks  []struct {
					BlockID string `json:"block_id"`
					Label   string `json:"label"`
				} `json:"blocks"`
			} `json:"layers"`
		}{
			{
				WindowID: "w1",
				Label:    "main",
				Layers: []struct {
					LayerID string     `json:"layer_id"`
					Kind    string     `json:"kind"`
					State   string     `json:"state"`
					Bounds  [4]float64 `json:"bounds"`
					Blocks  []struct {
						BlockID string `json:"block_id"`
						Label   string `json:"label"`
					} `json:"blocks"`
				}{{LayerID: "l1", Kind: "tiled", Blocks: blocks}},
			},
		},
	}
}
