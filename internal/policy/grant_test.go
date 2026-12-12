package policy

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

func TestGrantKeyResolutionAndLoadOrCreate(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	xdg := filepath.Join(tmp, "xdg-state")
	workdir := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(workdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workdir, ".bsq.env"), []byte("BSQ_GRANT_KEY_PATH=/from/dotenv/grant.key\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	getenvEmpty := func(string) string { return "" }
	getenvXDG := func(k string) string {
		if k == "XDG_STATE_HOME" {
			return xdg
		}
		return ""
	}
	getenvEnv := func(k string) string {
		if k == bsq.EnvGrantKeyPath {
			return "/from/env/grant.key"
		}
		return ""
	}

	if got := ResolveGrantKeyPath("/explicit/grant.key", workdir, getenvEnv); got != "/explicit/grant.key" {
		t.Fatalf("explicit precedence = %q, want /explicit/grant.key", got)
	}
	if got := ResolveGrantKeyPath("", workdir, getenvEnv); got != "/from/env/grant.key" {
		t.Fatalf("env precedence = %q, want /from/env/grant.key", got)
	}
	if got := ResolveGrantKeyPath("", workdir, getenvEmpty); got != "/from/dotenv/grant.key" {
		t.Fatalf("dotenv precedence = %q, want /from/dotenv/grant.key", got)
	}
	if got := ResolveGrantKeyPath("", "", getenvXDG); got != filepath.Join(xdg, "bsq", "grant.key") {
		t.Fatalf("default precedence = %q", got)
	}

	keyPath := filepath.Join(xdg, "bsq", "grant.key")
	key1, err := LoadOrCreateGrantKey(keyPath)
	if err != nil {
		t.Fatalf("LoadOrCreateGrantKey create: %v", err)
	}
	if len(key1) != 32 {
		t.Fatalf("generated key len = %d, want 32", len(key1))
	}

	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("key perms = %o, want 0600", perm)
	}
	dirInfo, err := os.Stat(filepath.Dir(keyPath))
	if err != nil {
		t.Fatal(err)
	}
	if perm := dirInfo.Mode().Perm(); perm != 0o700 {
		t.Fatalf("key dir perms = %o, want 0700", perm)
	}

	key2, err := LoadOrCreateGrantKey(keyPath)
	if err != nil {
		t.Fatalf("LoadOrCreateGrantKey reload: %v", err)
	}
	if string(key1) != string(key2) {
		t.Fatal("reloaded key did not match created key")
	}

	emptyKey := filepath.Join(tmp, "empty.key")
	if err := os.WriteFile(emptyKey, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateGrantKey(emptyKey); err == nil {
		t.Fatal("expected error for empty grant key file")
	}
}

func TestGrantSignAndVerify(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	root, err := canonicaliseExistingPath(tmp)
	if err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "internal", "pkg")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	key := []byte("0123456789abcdef0123456789abcdef")
	now := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)

	grant := WorktreeGrant{
		Version:      WorktreeGrantVersion,
		RunID:        "run-1",
		Session:      "FD-Test",
		Role:         RoleBuilder,
		TaskID:       "PR-1C",
		AgentID:      "wave1-policy-builder",
		WorktreeRoot: root,
		AllowedGlobs: []string{"internal/bsq/**"},
		DeniedGlobs:  []string{".github/**"},
		IssuedAt:     now.Add(-time.Minute).Format(time.RFC3339),
		ExpiresAt:    now.Add(time.Hour).Format(time.RFC3339),
	}

	signed, err := SignWorktreeGrant(grant, key)
	if err != nil {
		t.Fatalf("SignWorktreeGrant: %v", err)
	}
	if len(signed.Signature) != 64 {
		t.Fatalf("signature len = %d, want 64", len(signed.Signature))
	}

	if err := VerifyWorktreeGrant(signed, sub, key, now); err != nil {
		t.Fatalf("VerifyWorktreeGrant valid subdir: %v", err)
	}

	tampered := signed
	tampered.Role = RoleCTO
	if err := VerifyWorktreeGrant(tampered, sub, key, now); err == nil {
		t.Fatal("expected tampered role to fail verification")
	}

	if err := VerifyWorktreeGrant(signed, sub, []byte("wrong-key-wrong-key-wrong-key-12"), now); err == nil {
		t.Fatal("expected wrong key to fail verification")
	}

	if err := VerifyWorktreeGrant(signed, sub, key, now.Add(2*time.Hour)); err == nil {
		t.Fatal("expected expired grant to fail verification")
	}

	outside := filepath.Dir(root)
	if err := VerifyWorktreeGrant(signed, outside, key, now); err == nil {
		t.Fatal("expected out-of-root cwd to fail verification")
	}
}

func TestGrantWriteReissueAndLinkedWorktreeExclude(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	tmp := t.TempDir()
	mainRepo := filepath.Join(tmp, "main-repo")
	if err := os.MkdirAll(mainRepo, 0o755); err != nil {
		t.Fatal(err)
	}

	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
		}
		return string(out)
	}

	runGit(mainRepo, "init", "-b", "main")
	runGit(mainRepo, "config", "user.email", "test@example.com")
	runGit(mainRepo, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(mainRepo, "README.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(mainRepo, "add", "README.md")
	runGit(mainRepo, "commit", "-m", "init")

	wt := filepath.Join(tmp, "linked-wt")
	runGit(mainRepo, "worktree", "add", "-b", "feat/wt", wt, "main")

	// Verify .git in linked worktree is a file (gitfile), not a directory.
	gitInfo, err := os.Stat(filepath.Join(wt, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	if gitInfo.IsDir() {
		t.Fatal("expected linked worktree .git to be a gitfile")
	}

	key := []byte("0123456789abcdef0123456789abcdef")
	now := time.Now().UTC()
	g := WorktreeGrant{
		Version:      WorktreeGrantVersion,
		RunID:        "run-wt",
		Session:      "FD-Test",
		Role:         RoleBuilder,
		TaskID:       "task-1",
		AgentID:      "builder-1",
		IssuedAt:     now.Format(time.RFC3339),
		ExpiresAt:    now.Add(time.Hour).Format(time.RFC3339),
		AllowedGlobs: []string{"**"},
	}

	grantPath, err := WriteWorktreeGrant(wt, g, key)
	if err != nil {
		t.Fatalf("WriteWorktreeGrant: %v", err)
	}
	st, err := os.Stat(grantPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := st.Mode().Perm(); perm != 0o444 {
		t.Fatalf("grant file perms = %o, want 0444", perm)
	}

	// Re-issue over existing 0444 file must succeed cleanly.
	g.TaskID = "task-2"
	if _, err := WriteWorktreeGrant(wt, g, key); err != nil {
		t.Fatalf("re-issue WriteWorktreeGrant over 0444: %v", err)
	}

	// Ensure git status is clean (i.e. .bsq/ was excluded via git rev-parse --git-path info/exclude).
	statusOut := runGit(wt, "status", "--porcelain")
	if strings.TrimSpace(statusOut) != "" {
		t.Fatalf("expected clean git status after WriteWorktreeGrant, got:\n%s", statusOut)
	}

	// FindWorktreeGrant from nested subdir finds the grant.
	nested := filepath.Join(wt, "a", "b")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	found, ok := FindWorktreeGrant(nested)
	if !ok || found != grantPath {
		t.Fatalf("FindWorktreeGrant(%q) = (%q, %v), want (%q, true)", nested, found, ok, grantPath)
	}
}

func TestGrantResolveEffectiveRolePrecedence(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	root, err := canonicaliseExistingPath(tmp)
	if err != nil {
		t.Fatal(err)
	}
	// Mark as git repo boundary so FindWorktreeGrant stops cleanly.
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}

	key := []byte("0123456789abcdef0123456789abcdef")
	now := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)

	// 1. No grant + empty env -> non-FlightDeck session.
	res := ResolveEffectiveRole(root, nil, func(string) string { return "" }, key, now)
	if res.FailClosed || res.Role != "" {
		t.Fatalf("expected non-FlightDeck role, got %+v", res)
	}

	// 2. No grant + BSQ_ROLE=orchestrator -> cos.
	res = ResolveEffectiveRole(root, nil, func(k string) string {
		if k == "BSQ_ROLE" {
			return "orchestrator"
		}
		return ""
	}, key, now)
	if res.FailClosed || res.Role != RoleCoS {
		t.Fatalf("expected cos role, got %+v", res)
	}

	// 3. No grant + BSQ_ROLE=pm -> pm.
	res = ResolveEffectiveRole(root, nil, func(k string) string {
		if k == "BSQ_ROLE" {
			return "pm"
		}
		return ""
	}, key, now)
	if res.FailClosed || res.Role != RolePM {
		t.Fatalf("expected pm role, got %+v", res)
	}

	// 4. No grant + BSQ_ROLE=builder -> fail closed (prevents env spoofing).
	res = ResolveEffectiveRole(root, nil, func(k string) string {
		if k == "BSQ_ROLE" {
			return "builder"
		}
		return ""
	}, key, now)
	if !res.FailClosed {
		t.Fatalf("expected ungranted builder to fail closed, got %+v", res)
	}

	// 5. Valid grant overrides BSQ_ROLE=orchestrator (agy worker inheritance).
	g := WorktreeGrant{
		Version:      WorktreeGrantVersion,
		RunID:        "run-1",
		Session:      "FD-Test",
		Role:         RoleBuilder,
		TaskID:       "PR-1C",
		AgentID:      "builder-1",
		WorktreeRoot: root,
		AllowedGlobs: []string{"internal/**"},
		IssuedAt:     now.Add(-time.Minute).Format(time.RFC3339),
		ExpiresAt:    now.Add(time.Hour).Format(time.RFC3339),
	}
	signed, err := SignWorktreeGrant(g, key)
	if err != nil {
		t.Fatal(err)
	}
	grantFile := filepath.Join(root, WorktreeGrantRelPath)
	if err := os.MkdirAll(filepath.Dir(grantFile), 0o755); err != nil {
		t.Fatal(err)
	}
	// Write via json directly since root has a mock .git dir without git init.
	raw, err := canonicalGrantPayload(signed)
	if err != nil {
		t.Fatal(err)
	}
	_ = raw
	// Use WriteWorktreeGrant? No, mock .git dir isn't a real git repo; write signed JSON directly.
	if err := os.WriteFile(grantFile, []byte(`{"version":1,"run_id":"run-1","session":"FD-Test","role":"builder","task_id":"PR-1C","agent_id":"builder-1","worktree_root":"`+root+`","allowed_globs":["internal/**"],"denied_globs":[],"issued_at":"`+signed.IssuedAt+`","expires_at":"`+signed.ExpiresAt+`","signature":"`+signed.Signature+`"}`), 0o444); err != nil {
		t.Fatal(err)
	}

	res = ResolveEffectiveRole(root, nil, func(k string) string {
		if k == "BSQ_ROLE" {
			return "orchestrator"
		}
		return ""
	}, key, now)
	if res.FailClosed || res.Role != RoleBuilder || res.Grant == nil {
		t.Fatalf("expected grant role builder overriding orchestrator env, got %+v", res)
	}

	// 6. Expired grant -> fail closed even if BSQ_ROLE is empty.
	res = ResolveEffectiveRole(root, nil, func(string) string { return "" }, key, now.Add(2*time.Hour))
	if !res.FailClosed {
		t.Fatalf("expected expired grant to fail closed, got %+v", res)
	}
}

func TestWorktreeGrantSpecDigestCompatibilityAndBinding(t *testing.T) {
	t.Parallel()
	rawRoot := t.TempDir()
	root, err := canonicaliseExistingPath(rawRoot)
	if err != nil {
		t.Fatalf("canonicaliseExistingPath: %v", err)
	}
	key := []byte("0123456789abcdef0123456789abcdef")
	now := time.Now().UTC()

	// Legacy v1 grant without SpecDigest signs identically whether SpecDigest is omitted.
	base := WorktreeGrant{
		Version:      WorktreeGrantVersion,
		RunID:        "run-compat",
		Session:      "BS-Test",
		Role:         RoleBuilder,
		TaskID:       "task-1",
		AgentID:      "builder-1",
		WorktreeRoot: root,
		AllowedGlobs: []string{"internal/**"},
		DeniedGlobs:  []string{},
		IssuedAt:     now.Add(-time.Minute).Format(time.RFC3339),
		ExpiresAt:    now.Add(time.Hour).Format(time.RFC3339),
	}
	payload, err := canonicalGrantPayload(base)
	if err != nil {
		t.Fatalf("canonicalGrantPayload: %v", err)
	}
	if strings.Contains(string(payload), "spec_digest") {
		t.Fatalf("expected spec_digest to be omitted when empty, got %s", string(payload))
	}

	// Grant with SpecDigest binds it into the HMAC signature.
	withSpec := base
	withSpec.SpecDigest = strings.Repeat("a", 64)
	signed, err := SignWorktreeGrant(withSpec, key)
	if err != nil {
		t.Fatalf("SignWorktreeGrant with spec_digest: %v", err)
	}
	if err := VerifyWorktreeGrant(signed, root, key, now); err != nil {
		t.Fatalf("VerifyWorktreeGrant valid spec_digest: %v", err)
	}

	tampered := signed
	tampered.SpecDigest = strings.Repeat("b", 64)
	if err := VerifyWorktreeGrant(tampered, root, key, now); err == nil {
		t.Fatal("expected tampered spec_digest to fail HMAC verification")
	}
}
