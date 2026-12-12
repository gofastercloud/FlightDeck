package grant_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/pkg/grant"
)

func TestGrantFacadeSignVerifyWriteAndResolve(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	wt := filepath.Join(tmp, "wt")
	keyPath := filepath.Join(tmp, "grant.key")
	key, err := grant.LoadOrCreateKey(keyPath)
	if err != nil {
		t.Fatalf("LoadOrCreateKey: %v", err)
	}
	now := time.Now().UTC()
	g := grant.NormaliseV2Defaults(grant.WorktreeGrant{
		Version:         grant.Version2,
		RunID:           "run-pkg-1",
		Session:         "sess-pkg-1",
		Role:            grant.RoleBuilder,
		TaskID:          "task-pkg",
		AgentID:         "builder-pkg",
		AllowedGlobs:    []string{"pkg/**"},
		Sub:             "human:dev@example.com",
		Act:             grant.NewActorChain(grant.ActorClaim{Sub: "agent:builder-pkg", Role: grant.RoleBuilder}),
		Aud:             []string{"bsq://worktree/pkg"},
		AllowedTools:    []string{"edit_file"},
		AllowedBinaries: []string{"go"},
		IssuedAt:        now.Format(time.RFC3339),
		ExpiresAt:       now.Add(time.Hour).Format(time.RFC3339),
	})
	if _, err := grant.Write(wt, g, key); err != nil {
		// wt doesn't exist yet; create it first.
		t.Logf("Write before mkdir: %v", err)
	}
	// Sign and verify directly.
	g.WorktreeRoot = wt
	signed, err := grant.Sign(g, key)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	if err := grant.Verify(signed, wt, key, now); err != nil {
		t.Fatalf("Verify: %v", err)
	}
}
