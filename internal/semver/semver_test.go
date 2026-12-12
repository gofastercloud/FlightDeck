package semver

import (
	"testing"
)

func TestParseAndCompare(t *testing.T) {
	valid := []struct {
		raw  string
		want Version
	}{
		{"v0.0.1", Version{Major: 0, Minor: 0, Patch: 1}},
		{"v1.4.0", Version{Major: 1, Minor: 4, Patch: 0}},
		{"v1.4.0-rc.1", Version{Major: 1, Minor: 4, Patch: 0, IsRC: true, RC: 1}},
		{"v1.4.0-rc.12", Version{Major: 1, Minor: 4, Patch: 0, IsRC: true, RC: 12}},
		{"v2.0.0-rc.0", Version{Major: 2, Minor: 0, Patch: 0, IsRC: true, RC: 0}},
	}
	for _, tc := range valid {
		got, err := Parse(tc.raw)
		if err != nil {
			t.Fatalf("Parse(%q) unexpected error: %v", tc.raw, err)
		}
		if got != tc.want {
			t.Errorf("Parse(%q) = %+v, want %+v", tc.raw, got, tc.want)
		}
		if got.String() != tc.raw {
			t.Errorf("Version.String() = %q, want %q", got.String(), tc.raw)
		}
	}

	invalid := []string{
		"",
		"1.4.0",
		"v1.4",
		"v1.4.0.1",
		"v01.4.0",
		"v1.04.0",
		"v1.4.0-alpha.1",
		"v1.4.0-rc",
		"v1.4.0-rc.01",
		"v1.4.0+build.1",
		"v-1.0.0",
	}
	for _, raw := range invalid {
		if _, err := Parse(raw); err == nil {
			t.Errorf("Parse(%q) expected error, got nil", raw)
		}
	}

	ordered := []string{
		"v1.3.0",
		"v1.3.1",
		"v1.4.0-rc.1",
		"v1.4.0-rc.2",
		"v1.4.0-rc.10",
		"v1.4.0",
		"v2.0.0-rc.1",
		"v2.0.0",
	}
	for i := 0; i < len(ordered)-1; i++ {
		a, _ := Parse(ordered[i])
		b, _ := Parse(ordered[i+1])
		if a.Compare(b) != -1 {
			t.Errorf("%s.Compare(%s) = %d, want -1", a, b, a.Compare(b))
		}
		if b.Compare(a) != 1 {
			t.Errorf("%s.Compare(%s) = %d, want 1", b, a, b.Compare(a))
		}
		if a.Compare(a) != 0 {
			t.Errorf("%s.Compare(%s) = %d, want 0", a, a, a.Compare(a))
		}
	}
}

func TestValidateConventionalTitle(t *testing.T) {
	valid := []string{
		"feat: add release gate",
		"feat(release): add prescriptive SemVer enforcement (#298)",
		"fix(policy/semver): fail closed on dirty tree",
		"feat!: drop legacy config",
		"refactor(cli)!: remove old flags",
		"docs: update changelog",
		"chore: bump deps",
		"test: add unit tests",
		"build: update go version",
		"ci: trim workflow matrix",
		"style: format code",
		"perf: cache git tag lookup",
		"revert: undo broken commit",
	}
	for _, title := range valid {
		if err := ValidateConventionalTitle(title); err != nil {
			t.Errorf("ValidateConventionalTitle(%q) unexpected error: %v", title, err)
		}
	}

	invalid := []string{
		"",
		"   ",
		"Update README",
		"WIP: fix bug",
		"feat:",
		"feat:   ",
		"feat(): empty scope",
		"feat(bad scope): spaces in scope",
		"unknown(scope): bad type",
		"feat: line1\nline2",
	}
	for _, title := range invalid {
		if err := ValidateConventionalTitle(title); err == nil {
			t.Errorf("ValidateConventionalTitle(%q) expected error, got nil", title)
		}
	}
}

func TestComputeMinimumBumpAndSatisfiesBump(t *testing.T) {
	patchCommits := []Commit{
		{Hash: "1", Subject: "fix: handle nil pointer"},
		{Hash: "2", Subject: "docs(readme): clarify usage"},
	}
	if b, q := ComputeMinimumBump(patchCommits); b != BumpPatch || len(q) != 2 {
		t.Errorf("got (%s, %d), want (patch, 2)", b, len(q))
	}

	minorCommits := []Commit{
		{Hash: "1", Subject: "fix: handle nil pointer"},
		{Hash: "2", Subject: "feat(cli): add bsq release"},
	}
	if b, q := ComputeMinimumBump(minorCommits); b != BumpMinor || len(q) != 2 {
		t.Errorf("got (%s, %d), want (minor, 2)", b, len(q))
	}

	majorBang := []Commit{
		{Hash: "1", Subject: "feat(api)!: change response schema"},
	}
	if b, _ := ComputeMinimumBump(majorBang); b != BumpMajor {
		t.Errorf("got %s, want major", b)
	}

	majorFooter := []Commit{
		{Hash: "1", Subject: "feat: new config", Body: "Some notes\n\nBREAKING CHANGE: removes old key"},
	}
	if b, _ := ComputeMinimumBump(majorFooter); b != BumpMajor {
		t.Errorf("got %s, want major", b)
	}

	majorDashFooter := []Commit{
		{Hash: "1", Subject: "fix: auth", Body: "BREAKING-CHANGE: token format changed"},
	}
	if b, _ := ComputeMinimumBump(majorDashFooter); b != BumpMajor {
		t.Errorf("got %s, want major", b)
	}

	v130, _ := Parse("v1.3.0")
	v131, _ := Parse("v1.3.1")
	v140rc1, _ := Parse("v1.4.0-rc.1")
	v140, _ := Parse("v1.4.0")
	v200, _ := Parse("v2.0.0")

	if err := SatisfiesBump(true, v130, v131, BumpMinor); err == nil {
		t.Error("expected under-bump error for v1.3.0 -> v1.3.1 with minor bump")
	}
	if err := SatisfiesBump(true, v130, v140rc1, BumpMinor); err != nil {
		t.Errorf("unexpected error for v1.3.0 -> v1.4.0-rc.1 with minor bump: %v", err)
	}
	if err := SatisfiesBump(true, v130, v140, BumpMinor); err != nil {
		t.Errorf("unexpected error for v1.3.0 -> v1.4.0 with minor bump: %v", err)
	}
	if err := SatisfiesBump(true, v130, v140, BumpMajor); err == nil {
		t.Error("expected under-bump error for v1.3.0 -> v1.4.0 with major bump")
	}
	if err := SatisfiesBump(true, v130, v200, BumpMajor); err != nil {
		t.Errorf("unexpected error for v1.3.0 -> v2.0.0 with major bump: %v", err)
	}
	if err := SatisfiesBump(true, v140, v140, BumpPatch); err == nil {
		t.Error("expected monotonic error for v1.4.0 -> v1.4.0")
	}
	if err := SatisfiesBump(true, v140rc1, v140, BumpMinor); err != nil {
		t.Errorf("unexpected error graduating v1.4.0-rc.1 -> v1.4.0: %v", err)
	}
}

func TestValidateChangelogHeader(t *testing.T) {
	changelog := "# Changelog\n\n## [v1.4.0] - 2026-12-12\n- Added release gate\n\n## v1.3.0\n- Initial\n"
	if err := ValidateChangelogHeader(changelog, "v1.4.0"); err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if err := ValidateChangelogHeader(changelog, "v1.3.0"); err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if err := ValidateChangelogHeader(changelog, "v1.4.0-rc.1"); err == nil {
		t.Error("expected mismatch error for v1.4.0-rc.1 against v1.4.0")
	}
	if err := ValidateChangelogHeader(changelog, "v1.5.0"); err == nil {
		t.Error("expected mismatch error for missing v1.5.0")
	}
}
