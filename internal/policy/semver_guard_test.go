package policy

import (
	"errors"
	"strings"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/semver"
)

type fakeSemVerProber struct {
	state SemVerRepoState
	err   error
}

func (f fakeSemVerProber) ProbeRepo(_ string) (SemVerRepoState, error) {
	return f.state, f.err
}

func TestSemVerGuard_ReadOnlyAndUnrelatedAllowed(t *testing.T) {
	failingProber := fakeSemVerProber{err: errors.New("should not be probed")}
	allowed := []string{
		"git tag",
		"git tag -l",
		"git tag --list 'v*'",
		"git tag -v v1.4.0",
		"git tag -d v1.4.0",
		"git status",
		"go test ./...",
		"gh release list",
		"bsq gh release view v1.4.0",
		"gh release create --help",
	}
	for _, cmd := range allowed {
		dec := EvaluateSemVerGuard("Bash", map[string]any{"command": cmd}, ".", "", failingProber)
		if !dec.Allowed {
			t.Errorf("command %q unexpectedly denied: %s", cmd, dec.Reason)
		}
	}
}

func TestSemVerGuard_BlocksInvalidTagAndRepoState(t *testing.T) {
	cleanMain := fakeSemVerProber{
		state: SemVerRepoState{
			Branch:    "main",
			Dirty:     false,
			LatestTag: "v1.3.0",
			CommitsSince: []semver.Commit{
				{Hash: "abc", Subject: "fix: patch bug"},
			},
		},
	}

	cases := []struct {
		name     string
		cmd      string
		prober   SemVerProber
		override string
		wantOK   bool
		wantSub  string
	}{
		{
			name:    "invalid semver format",
			cmd:     "git tag 1.3.1",
			prober:  cleanMain,
			wantOK:  false,
			wantSub: "must start with 'v'",
		},
		{
			name:    "invalid prerelease format",
			cmd:     "git tag -a v1.4.0-alpha.1 -m 'alpha'",
			prober:  cleanMain,
			wantOK:  false,
			wantSub: "only -rc.N",
		},
		{
			name:    "not monotonic",
			cmd:     "bsq gh release create v1.3.0 --notes 'dup'",
			prober:  cleanMain,
			wantOK:  false,
			wantSub: "monotonically greater",
		},
		{
			name: "dirty tree",
			cmd:  "git tag v1.3.1",
			prober: fakeSemVerProber{state: SemVerRepoState{
				Branch: "main", Dirty: true, LatestTag: "v1.3.0",
			}},
			wantOK:  false,
			wantSub: "dirty",
		},
		{
			name: "non-main branch",
			cmd:  "gh release create v1.3.1",
			prober: fakeSemVerProber{state: SemVerRepoState{
				Branch: "feat/foo", Dirty: false, LatestTag: "v1.3.0",
			}},
			wantOK:  false,
			wantSub: "must be on 'main'",
		},
		{
			name:    "prober failure fails closed",
			cmd:     "git tag v1.3.1",
			prober:  fakeSemVerProber{err: errors.New("not a git repo")},
			wantOK:  false,
			wantSub: "failed closed",
		},
		{
			name:   "valid patch bump",
			cmd:    "git tag -a v1.3.1 -m 'patch'",
			prober: cleanMain,
			wantOK: true,
		},
		{
			name:   "valid gh release create",
			cmd:    "bsq gh release create v1.3.1 --title 'v1.3.1'",
			prober: cleanMain,
			wantOK: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dec := EvaluateSemVerGuard("run_command", map[string]any{"CommandLine": tc.cmd}, ".", tc.override, tc.prober)
			if dec.Allowed != tc.wantOK {
				t.Fatalf("cmd=%q allowed=%v (reason=%q), want %v", tc.cmd, dec.Allowed, dec.Reason, tc.wantOK)
			}
			if !tc.wantOK && !strings.Contains(dec.Reason, tc.wantSub) {
				t.Errorf("reason %q missing %q", dec.Reason, tc.wantSub)
			}
		})
	}
}

func TestSemVerGuard_UnderBumpAndOverride(t *testing.T) {
	featProber := fakeSemVerProber{
		state: SemVerRepoState{
			Branch:    "main",
			Dirty:     false,
			LatestTag: "v1.3.0",
			CommitsSince: []semver.Commit{
				{Hash: "1", Subject: "fix: bug"},
				{Hash: "2", Subject: "feat(cli): add release gate"},
			},
		},
	}

	// Patch bump when feat landed -> blocked without override
	dec := EvaluateSemVerGuard("Bash", map[string]any{"command": "git tag v1.3.1"}, ".", "", featProber)
	if dec.Allowed {
		t.Fatal("expected under-bump v1.3.1 to be blocked when feat: landed")
	}
	if !strings.Contains(dec.Reason, "under-bumps") {
		t.Errorf("expected under-bumps in reason, got %q", dec.Reason)
	}

	// With override reason -> allowed
	dec = EvaluateSemVerGuard("Bash", map[string]any{"command": "git tag v1.3.1"}, ".", "hotfix backport only", featProber)
	if !dec.Allowed {
		t.Fatalf("expected override to allow v1.3.1, got: %s", dec.Reason)
	}

	// Minor bump -> allowed without override
	dec = EvaluateSemVerGuard("Bash", map[string]any{"command": "git tag v1.4.0"}, ".", "", featProber)
	if !dec.Allowed {
		t.Fatalf("expected v1.4.0 to be allowed, got: %s", dec.Reason)
	}
}
