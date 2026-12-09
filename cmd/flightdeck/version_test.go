package main

import "testing"

func TestFormatVersion(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "default dev", in: "dev", want: "flightdeck dev"},
		{name: "semver tag", in: "v0.1.0", want: "flightdeck v0.1.0"},
		{name: "trimmed", in: "  v0.1.0-1-gabcdef  ", want: "flightdeck v0.1.0-1-gabcdef"},
		{name: "empty fallback", in: "", want: "flightdeck dev"},
		{name: "whitespace fallback", in: "   ", want: "flightdeck dev"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatVersion(tc.in); got != tc.want {
				t.Fatalf("formatVersion(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestVersionDefault(t *testing.T) {
	if Version != "dev" {
		t.Fatalf("Version = %q, want %q", Version, "dev")
	}
}
