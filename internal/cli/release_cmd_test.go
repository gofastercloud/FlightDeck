package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/policy"
	"github.com/gofastercloud/bordersquirrel/internal/semver"
)

type cliFakeProber struct {
	state policy.SemVerRepoState
	err   error
}

func (f cliFakeProber) ProbeRepo(_ string) (policy.SemVerRepoState, error) {
	return f.state, f.err
}

func TestReleaseCmd_Next(t *testing.T) {
	deps := releaseCmdDeps{
		prober: cliFakeProber{
			state: policy.SemVerRepoState{
				Branch:    "main",
				Dirty:     false,
				LatestTag: "v1.3.0",
				CommitsSince: []semver.Commit{
					{Hash: "1111111", Subject: "fix(hook): trim whitespace"},
					{Hash: "2222222", Subject: "feat(release): add gate"},
				},
			},
		},
	}

	var stdout, stderr bytes.Buffer
	code := runReleaseCmdWithDeps([]string{"next", "--json"}, &stdout, &stderr, deps)
	if code != 0 {
		t.Fatalf("release next exit=%d stderr=%q", code, stderr.String())
	}

	var rep ReleaseNextReport
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatalf("unmarshal json: %v", err)
	}
	if rep.NextVersion != "v1.4.0" || rep.BumpLevel != "minor" || rep.LatestTag != "v1.3.0" || len(rep.QualifyingCommits) != 2 {
		t.Fatalf("unexpected report: %+v", rep)
	}
}

func TestReleaseCmd_Check(t *testing.T) {
	tmp := t.TempDir()
	changelog := "# Changelog\n\n## [v1.4.0] - 2026-12-12\n- Release gate\n"
	if err := os.WriteFile(filepath.Join(tmp, "CHANGELOG.md"), []byte(changelog), 0o644); err != nil {
		t.Fatal(err)
	}

	baseDeps := releaseCmdDeps{
		prober: cliFakeProber{
			state: policy.SemVerRepoState{
				Branch:    "main",
				Dirty:     false,
				LatestTag: "v1.3.0",
				CommitsSince: []semver.Commit{
					{Hash: "2222222", Subject: "feat(release): add gate"},
				},
			},
		},
		ciChecker: func(_ context.Context, _ string) error { return nil },
	}

	t.Run("passes with matching changelog and green CI", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runReleaseCmdWithDeps([]string{"check", "v1.4.0", "--dir", tmp, "--json"}, &stdout, &stderr, baseDeps)
		if code != 0 {
			t.Fatalf("expected pass, got exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
		}
	})

	t.Run("blocks changelog mismatch", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runReleaseCmdWithDeps([]string{"check", "v1.4.1", "--dir", tmp, "--json"}, &stdout, &stderr, baseDeps)
		if code == 0 {
			t.Fatalf("expected failure for missing changelog heading v1.4.1, got exit=0")
		}
		if !strings.Contains(stdout.String(), `"check": "changelog"`) {
			t.Fatalf("expected changelog failure in JSON, got %s", stdout.String())
		}
	})

	t.Run("blocks under-bump and allows with override-reason", func(t *testing.T) {
		if err := os.WriteFile(filepath.Join(tmp, "CHANGELOG.md"), []byte("# Changelog\n\n## [v1.3.1]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		code := runReleaseCmdWithDeps([]string{"check", "v1.3.1", "--dir", tmp, "--json"}, &stdout, &stderr, baseDeps)
		if code == 0 {
			t.Fatalf("expected under-bump failure")
		}
		if !strings.Contains(stdout.String(), `"check": "conventional_bump"`) {
			t.Fatalf("expected conventional_bump failure, got %s", stdout.String())
		}

		stdout.Reset()
		stderr.Reset()
		code = runReleaseCmdWithDeps([]string{"check", "v1.3.1", "--dir", tmp, "--override-reason", "patch backport", "--json"}, &stdout, &stderr, baseDeps)
		if code != 0 {
			t.Fatalf("expected override-reason to pass, got exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
		}
	})

	t.Run("blocks failing CI unless --skip-ci", func(t *testing.T) {
		if err := os.WriteFile(filepath.Join(tmp, "CHANGELOG.md"), []byte(changelog), 0o644); err != nil {
			t.Fatal(err)
		}
		failingCIDeps := baseDeps
		failingCIDeps.ciChecker = func(_ context.Context, _ string) error { return errors.New("CI red") }

		var stdout, stderr bytes.Buffer
		code := runReleaseCmdWithDeps([]string{"check", "v1.4.0", "--dir", tmp}, &stdout, &stderr, failingCIDeps)
		if code == 0 {
			t.Fatal("expected CI failure to block")
		}
		if !strings.Contains(stderr.String(), "[ci]") {
			t.Errorf("expected [ci] failure, got %s", stderr.String())
		}

		stdout.Reset()
		stderr.Reset()
		code = runReleaseCmdWithDeps([]string{"check", "v1.4.0", "--dir", tmp, "--skip-ci"}, &stdout, &stderr, failingCIDeps)
		if code != 0 {
			t.Fatalf("expected --skip-ci to pass, got exit=%d stderr=%s", code, stderr.String())
		}
	})
}

func TestReleaseCmd_Cut(t *testing.T) {
	tmp := t.TempDir()
	var tagged, released string
	deps := releaseCmdDeps{
		prober: cliFakeProber{
			state: policy.SemVerRepoState{
				Branch:    "main",
				Dirty:     false,
				LatestTag: "v1.3.0",
				CommitsSince: []semver.Commit{
					{Hash: "2222222", Subject: "feat(release): add gate"},
				},
			},
		},
		ciChecker: func(_ context.Context, _ string) error { return nil },
		tagCreator: func(_ context.Context, _ string, version, _ string) error {
			tagged = version
			return nil
		},
		ghReleaser: func(_ context.Context, _ string, version string) error {
			released = version
			return nil
		},
	}

	// dry-run does not mutate
	var stdout, stderr bytes.Buffer
	code := runReleaseCmdWithDeps([]string{"cut", "v1.4.0", "--dir", tmp, "--dry-run"}, &stdout, &stderr, deps)
	if code != 0 || tagged != "" || released != "" {
		t.Fatalf("dry-run unexpected: code=%d tagged=%q released=%q stderr=%q", code, tagged, released, stderr.String())
	}

	// real cut creates tag and release
	stdout.Reset()
	stderr.Reset()
	code = runReleaseCmdWithDeps([]string{"cut", "v1.4.0", "--dir", tmp}, &stdout, &stderr, deps)
	if code != 0 || tagged != "v1.4.0" || released != "v1.4.0" {
		t.Fatalf("cut unexpected: code=%d tagged=%q released=%q stderr=%q", code, tagged, released, stderr.String())
	}
}
