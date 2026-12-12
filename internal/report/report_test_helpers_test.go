package report

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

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

func (m *mockRexRunner) recordedCalls() [][]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([][]string, len(m.calls))
	for i, c := range m.calls {
		out[i] = slices.Clone(c.args)
	}
	return out
}

type mockExitError struct {
	code int
	msg  string
}

func (e mockExitError) Error() string { return e.msg }
func (e mockExitError) ExitCode() int { return e.code }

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
	ingestFn    func(host, session string, msg bsq.FleetBoardMessage) (bsq.FleetBoardAck, error)
}

type fakeSentMessage struct {
	host, session, block, message string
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
	key := host + "/" + session + "/" + blockID + "/" + method
	if data, ok := f.blockMethod[key]; ok {
		return data, nil
	}
	return nil, errors.New("not found")
}

func (f *fakeFleetRunner) CapturePane(host, session, blockLabel string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := host + "/" + session + "/" + blockLabel
	if out, ok := f.captures[key]; ok {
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
	if f.ingestFn != nil {
		return f.ingestFn(host, session, msg)
	}
	if f.ingestErr != nil {
		return bsq.FleetBoardAck{}, f.ingestErr
	}
	return bsq.FleetBoardAck{AckedSeq: msg.Seq}, nil
}

func generateTestRSAKeyPair(t *testing.T) (*rsa.PrivateKey, []byte, []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	pkcs1 := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	})
	pkcs8Bytes, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal PKCS#8 key: %v", err)
	}
	pkcs8 := pem.EncodeToMemory(&pem.Block{
		Type:  "PRIVATE KEY",
		Bytes: pkcs8Bytes,
	})
	return key, pkcs1, pkcs8
}
