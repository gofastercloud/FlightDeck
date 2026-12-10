package runtime

import (
	"slices"
	"testing"
)

func TestFilterBlockBaseEnvStripsSecretsAndPreservesAllowlist(t *testing.T) {
	environ := []string{
		"PATH=/usr/local/bin:/usr/bin",
		"HOME=/home/alice",
		"USER=alice",
		"LOGNAME=alice",
		"SHELL=/bin/zsh",
		"TERM=screen-256color",
		"LANG=en_AU.UTF-8",
		"TMPDIR=/tmp",
		"TZ=Australia/Sydney",
		"SSH_AUTH_SOCK=/tmp/ssh-agent.sock",
		"LC_ALL=en_AU.UTF-8",
		"LC_CTYPE=UTF-8",
		"XDG_CONFIG_HOME=/home/alice/.config",
		"XDG_RUNTIME_DIR=/run/user/1000",
		"BSQ_SESSION=dev",
		"FLIGHTDECK_ROLE=builder",
		"GITHUB_TOKEN=ghp_secret",
		"GH_TOKEN=gho_secret",
		"AWS_SECRET_ACCESS_KEY=aws_secret",
		"ANTHROPIC_API_KEY=sk-ant-secret",
		"OPENAI_API_KEY=sk-openai-secret",
		"MALFORMED_ENTRY_NO_EQUALS",
		"=empty-key",
	}

	got := filterBlockBaseEnv(environ)
	want := []string{
		"BSQ_SESSION=dev",
		"FLIGHTDECK_ROLE=builder",
		"HOME=/home/alice",
		"LANG=en_AU.UTF-8",
		"LC_ALL=en_AU.UTF-8",
		"LC_CTYPE=UTF-8",
		"LOGNAME=alice",
		"PATH=/usr/local/bin:/usr/bin",
		"SHELL=/bin/zsh",
		"SSH_AUTH_SOCK=/tmp/ssh-agent.sock",
		"TERM=screen-256color",
		"TMPDIR=/tmp",
		"TZ=Australia/Sydney",
		"USER=alice",
		"XDG_CONFIG_HOME=/home/alice/.config",
		"XDG_RUNTIME_DIR=/run/user/1000",
	}

	if !slices.Equal(got, want) {
		t.Fatalf("filterBlockBaseEnv mismatch\ngot:  %v\nwant: %v", got, want)
	}
}

func TestBuildBlockEnvFromDefaultsAndOverrides(t *testing.T) {
	environ := []string{
		"PATH=/usr/bin",
		"GITHUB_TOKEN=ghp_secret",
		"BSQ_PROFILE=oss",
	}
	extra := map[string]string{
		"COLORTERM":   "truecolor",
		"BSQ_PROFILE": "custom",
		"CUSTOM_KEY":  "value",
	}

	got := buildBlockEnvFrom(environ, extra)
	want := []string{
		"BSQ_PROFILE=custom",
		"COLORTERM=truecolor",
		"CUSTOM_KEY=value",
		"PATH=/usr/bin",
		"TERM=xterm-256color",
	}

	if !slices.Equal(got, want) {
		t.Fatalf("buildBlockEnvFrom mismatch\ngot:  %v\nwant: %v", got, want)
	}
}
