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
			name:     "placeholder goal TBD",
			mutate:   func(s *Spec) { s.Goal = "Implement feature TBD" },
			wantCode: "PLACEHOLDER_GOAL",
		},
		{
			name:     "placeholder goal ???",
			mutate:   func(s *Spec) { s.Goal = "Do something ???" },
			wantCode: "PLACEHOLDER_GOAL",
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
			name:     "non_goal negates owned",
			mutate:   func(s *Spec) { s.NonGoals = []string{"Do not touch internal/spec"} },
			wantCode: "NON_GOAL_OWNED_CONTRADICTION",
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
		{
			name:     "unsafe verify command",
			mutate:   func(s *Spec) { s.VerifyCommands = []string{"git push --force origin main"} },
			wantCode: "UNSAFE_VERIFY_COMMAND",
		},
		{
			name:     "unsafe rm -rf /",
			mutate:   func(s *Spec) { s.VerifyCommands = []string{"rm -rf /"} },
			wantCode: "UNSAFE_VERIFY_COMMAND",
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

func TestValidateAdvisoryAndStrictPromotion(t *testing.T) {
	s := validTestSpec()
	s.Goal = "Clean up handler logic and handle appropriately etc."
	s.Interfaces = nil
	s.VerifyCommands = []string{"echo ok"}

	rep := Validate(s, ValidateOptions{Strict: false})
	if !rep.Valid {
		t.Fatalf("non-strict should be valid with only advisories, got blocking: %+v", rep.Blocking)
	}
	if len(rep.Advisory) != 3 {
		t.Fatalf("expected 3 advisory findings, got %d: %+v", len(rep.Advisory), rep.Advisory)
	}

	strictRep := Validate(s, ValidateOptions{Strict: true})
	if strictRep.Valid {
		t.Fatal("strict mode must fail when advisory findings exist")
	}
	if len(strictRep.Blocking) != 3 {
		t.Fatalf("expected 3 blocking findings in strict mode, got %d", len(strictRep.Blocking))
	}
}

func TestBuildFromBriefAndWriteLoad(t *testing.T) {
	md := `Task: brief-task-1

## Goal
Implement spec validation gate

## Owned Globs
- internal/spec/**
- internal/cli/spec_cmd.go

## Denied Globs
- internal/repomap/**

## Interfaces
- Validate|internal/spec/spec.go|func Validate(s *Spec, opts ValidateOptions) ValidationReport

## Non-Goals
- Do not modify repomap

## Verify Commands
- go test -race ./internal/spec/...
`
	s, rep := BuildFromBrief(md, InitOptions{})
	if !rep.Valid {
		t.Fatalf("expected valid spec from brief, got blocking: %+v", rep.Blocking)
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
	if loaded.Digest != s.Digest || loaded.TaskID != "brief-task-1" {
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
