package spec

import (
	"path/filepath"
	"strings"
	"testing"
)

func validTestSpec() *Spec {
	return &Spec{
		Version:     Version,
		TaskID:      "spec-gate-265",
		Goal:        "Implement deterministic pre-build spec contract gate",
		OwnedGlobs:  []string{"internal/spec/**", "internal/cli/spec_cmd.go"},
		DeniedGlobs: []string{"internal/repomap/**"},
		Interfaces: []InterfaceContract{
			{
				Name:      "Validate",
				Target:    "internal/spec/spec.go",
				Signature: "func Validate(s *Spec, opts ValidateOptions) ValidationReport",
			},
		},
		NonGoals:       []string{"Do not implement AST repo-map"},
		VerifyCommands: []string{"go test -race -count=1 ./internal/spec/..."},
	}
}

func TestValidateValidSpecAndDigestDeterminism(t *testing.T) {
	s1 := validTestSpec()
	r1 := Validate(s1, ValidateOptions{})
	if !r1.Valid {
		t.Fatalf("expected valid spec, got blocking: %+v", r1.Blocking)
	}
	if len(r1.Advisory) != 0 {
		t.Fatalf("expected zero advisories, got: %+v", r1.Advisory)
	}
	if len(r1.Digest) != 64 {
		t.Fatalf("expected 64-char sha256 digest, got %q", r1.Digest)
	}

	// Reordered slices, populated Ambiguities, and existing Digest must yield identical digest.
	s2 := validTestSpec()
	s2.OwnedGlobs = []string{"internal/cli/spec_cmd.go", "internal/spec/**"}
	s2.Digest = "deadbeef"
	s2.Ambiguities = []Finding{{Code: "X", Severity: SeverityAdvisory, Message: "ignored"}}

	d2, err := ComputeDigest(s2)
	if err != nil {
		t.Fatalf("ComputeDigest: %v", err)
	}
	if d2 != r1.Digest {
		t.Fatalf("digest mismatch: got %s, want %s", d2, r1.Digest)
	}
}

func TestValidateBlockingRules(t *testing.T) {
	cases := []struct {
		name     string
		mutate   func(*Spec)
		wantCode string
	}{
		{
			name:     "unsupported version",
			mutate:   func(s *Spec) { s.Version = 99 },
			wantCode: "UNSUPPORTED_VERSION",
		},
		{
			name:     "missing task_id",
			mutate:   func(s *Spec) { s.TaskID = "" },
			wantCode: "MISSING_TASK_ID",
		},
		{
			name:     "invalid task_id",
			mutate:   func(s *Spec) { s.TaskID = "Bad Task!" },
			wantCode: "INVALID_TASK_ID",
		},
		{
			name:     "blank goal",
			mutate:   func(s *Spec) { s.Goal = "   " },
			wantCode: "BLANK_GOAL",
		},
		{
			name:     "empty owned_globs",
			mutate:   func(s *Spec) { s.OwnedGlobs = nil },
			wantCode: "EMPTY_OWNED_GLOBS",
		},
		{
			name:     "path traversal",
			mutate:   func(s *Spec) { s.OwnedGlobs = []string{"../secret.go"} },
			wantCode: "UNSAFE_OWNED_GLOB",
		},
		{
			name:     "absolute path",
			mutate:   func(s *Spec) { s.OwnedGlobs = []string{"/etc/passwd"} },
			wantCode: "UNSAFE_OWNED_GLOB",
		},
		{
			name:     "overly broad star",
			mutate:   func(s *Spec) { s.OwnedGlobs = []string{"**"} },
			wantCode: "UNSAFE_OWNED_GLOB",
		},
		{
			name:     "credential .env",
			mutate:   func(s *Spec) { s.OwnedGlobs = []string{".env*"} },
			wantCode: "UNSAFE_OWNED_GLOB",
		},
		{
			name:     "credential pem",
			mutate:   func(s *Spec) { s.OwnedGlobs = []string{"certs/*.pem"} },
			wantCode: "UNSAFE_OWNED_GLOB",
		},
		{
			name:     "credential id_ed25519",
			mutate:   func(s *Spec) { s.OwnedGlobs = []string{"keys/id_ed25519"} },
			wantCode: "UNSAFE_OWNED_GLOB",
		},
		{
			name:     "owned denied overlap",
			mutate:   func(s *Spec) { s.DeniedGlobs = []string{"internal/spec/*.go"} },
			wantCode: "OWNED_DENIED_OVERLAP",
		},
		{
			name:     "empty non_goals",
			mutate:   func(s *Spec) { s.NonGoals = nil },
			wantCode: "EMPTY_NON_GOALS",
		},
		{
			name:     "goal equals non_goal",
			mutate:   func(s *Spec) { s.NonGoals = []string{s.Goal} },
			wantCode: "GOAL_NON_GOAL_CONTRADICTION",
		},
		{
			name: "conflicting interfaces",
			mutate: func(s *Spec) {
				s.Interfaces = append(s.Interfaces, InterfaceContract{
					Name:      "Validate",
					Target:    "internal/spec/spec.go",
					Signature: "func Validate() error",
				})
			},
			wantCode: "CONFLICTING_INTERFACE",
		},
		{
			name:     "empty verify_commands",
			mutate:   func(s *Spec) { s.VerifyCommands = nil },
			wantCode: "EMPTY_VERIFY_COMMANDS",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := validTestSpec()
			tc.mutate(s)
			rep := Validate(s, ValidateOptions{})
			if rep.Valid {
				t.Fatalf("expected invalid spec for %s", tc.name)
			}
			found := false
			for _, f := range rep.Blocking {
				if f.Code == tc.wantCode {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("expected blocking code %s, got %+v", tc.wantCode, rep.Blocking)
			}
		})
	}
}

func TestInitWriteAndLoad(t *testing.T) {
	ic, ok := ParseInterfaceFlag("Validate|internal/spec/spec.go|func Validate(s *Spec, opts ValidateOptions) ValidationReport")
	if !ok {
		t.Fatal("expected ParseInterfaceFlag to succeed")
	}
	s, rep := Init(InitOptions{
		TaskID:         "init-task-1",
		Goal:           "Implement spec validation gate",
		OwnedGlobs:     []string{"internal/spec/**", "internal/cli/spec_cmd.go"},
		DeniedGlobs:    []string{"internal/repomap/**"},
		Interfaces:     []InterfaceContract{ic},
		NonGoals:       []string{"Do not modify repomap"},
		VerifyCommands: []string{"go test -race ./internal/spec/..."},
	})
	if !rep.Valid {
		t.Fatalf("expected valid spec from Init, got blocking: %+v", rep.Blocking)
	}
	if s.Digest == "" {
		t.Fatal("expected populated digest")
	}

	tmp := filepath.Join(t.TempDir(), ".bsq", "spec.json")
	if err := Write(tmp, s); err != nil {
		t.Fatalf("Write: %v", err)
	}
	loaded, err := Load(tmp)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.Digest != s.Digest || loaded.TaskID != "init-task-1" {
		t.Fatalf("loaded spec mismatch: %+v", loaded)
	}
}

func TestCheckFilesAndFormatCriticContract(t *testing.T) {
	s := validTestSpec()
	findings := CheckFiles(s, []string{
		"internal/spec/spec.go",
		"internal/cli/spec_cmd.go",
		"internal/repomap/map.go",
		"README.md",
	})
	if len(findings) != 2 {
		t.Fatalf("expected 2 findings (1 denied, 1 out-of-scope), got %+v", findings)
	}
	if findings[0].Code != "DENIED_FILE_MODIFIED" || findings[1].Code != "OUT_OF_SCOPE_FILE" {
		t.Fatalf("unexpected finding codes: %+v", findings)
	}

	formatted := FormatCriticContract(s)
	for _, want := range []string{"## Pre-Build Spec Contract", "spec-gate-265", "internal/spec/**", "Validate", "Non-Goals", "Verify Commands"} {
		if !strings.Contains(formatted, want) {
			t.Fatalf("FormatCriticContract missing %q:\n%s", want, formatted)
		}
	}
}
