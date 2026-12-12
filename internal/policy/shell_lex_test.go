package policy

import (
	"testing"
)

func TestShellLexBasicQuotesAndSeparators(t *testing.T) {
	t.Parallel()
	prog, err := LexShell(`FOO=1 BAR="a b" echo 'hello; && world' $'line\n' && git status | head -n 5; true`)
	if err != nil {
		t.Fatalf("LexShell failed: %v", err)
	}
	if prog.Opaque {
		t.Fatalf("expected non-opaque program, got %q", prog.OpaqueReason)
	}
	if len(prog.Commands) != 4 {
		t.Fatalf("commands len = %d, want 4", len(prog.Commands))
	}
	c0 := prog.Commands[0]
	if len(c0.EnvAssigns) != 2 || c0.EnvAssigns[0] != "FOO=1" || c0.EnvAssigns[1] != "BAR=a b" {
		t.Fatalf("unexpected EnvAssigns: %v", c0.EnvAssigns)
	}
	if len(c0.Args) != 3 || c0.Args[0] != "echo" || c0.Args[1] != "hello; && world" {
		t.Fatalf("unexpected c0 Args: %v", c0.Args)
	}
	if c0.Separator != "&&" || prog.Commands[1].Separator != "|" || prog.Commands[2].Separator != ";" {
		t.Fatalf("unexpected separators: %q %q %q", c0.Separator, prog.Commands[1].Separator, prog.Commands[2].Separator)
	}
}

func TestShellLexRedirectionsAndFDDups(t *testing.T) {
	t.Parallel()
	prog, err := LexShell(`go test ./... >out.log 2>>err.log 2>&1 <in.txt &>/tmp/all.log`)
	if err != nil {
		t.Fatalf("LexShell failed: %v", err)
	}
	if len(prog.Commands) != 1 {
		t.Fatalf("commands len = %d, want 1", len(prog.Commands))
	}
	redirs := prog.Commands[0].Redirections
	if len(redirs) != 5 {
		t.Fatalf("redirections len = %d, want 5: %+v", len(redirs), redirs)
	}
	if redirs[0].Op != ">" || redirs[0].Target != "out.log" || redirs[0].IsDup {
		t.Fatalf("redir[0] = %+v", redirs[0])
	}
	if redirs[1].Op != ">>" || redirs[1].FD != "2" || redirs[1].Target != "err.log" {
		t.Fatalf("redir[1] = %+v", redirs[1])
	}
	if !redirs[2].IsDup || redirs[2].Target != "1" {
		t.Fatalf("expected 2>&1 to be marked IsDup, got %+v", redirs[2])
	}
	if redirs[3].Op != "<" || redirs[3].Target != "in.txt" {
		t.Fatalf("redir[3] = %+v", redirs[3])
	}
	if redirs[4].Op != "&>" || redirs[4].Target != "/tmp/all.log" {
		t.Fatalf("redir[4] = %+v", redirs[4])
	}
}

func TestShellLexSubshellsAndProcessSubstitution(t *testing.T) {
	t.Parallel()
	prog, err := LexShell("echo \"$(cat ~/.ssh/id_rsa)\" `git status` <(ls /tmp) >(tee /tmp/x)")
	if err != nil {
		t.Fatalf("LexShell failed: %v", err)
	}
	all := prog.AllCommands()
	if len(all) < 5 {
		t.Fatalf("expected >= 5 flattened commands (echo + 4 subshells), got %d", len(all))
	}
	foundCat := false
	foundTee := false
	for _, c := range all {
		if len(c.Args) > 0 && c.Args[0] == "cat" {
			foundCat = true
		}
		if len(c.Args) > 0 && c.Args[0] == "tee" {
			foundTee = true
		}
	}
	if !foundCat || !foundTee {
		t.Fatalf("expected cat and tee in flattened subshells: foundCat=%v foundTee=%v", foundCat, foundTee)
	}
}

func TestShellLexHeredocs(t *testing.T) {
	t.Parallel()
	cmd := "cat <<'EOF' > /tmp/out.txt\nrm -rf /\nEOF\necho done"
	prog, err := LexShell(cmd)
	if err != nil {
		t.Fatalf("LexShell heredoc failed: %v", err)
	}
	if len(prog.Commands) != 2 {
		t.Fatalf("commands len = %d, want 2: %+v", len(prog.Commands), prog.Commands)
	}
	if prog.Commands[0].Args[0] != "cat" || prog.Commands[1].Args[0] != "echo" {
		t.Fatalf("unexpected commands: %+v", prog.Commands)
	}

	// Unterminated heredoc must error and mark opaque.
	if p, err := LexShell("cat <<EOF\nhello"); err == nil || !p.Opaque {
		t.Fatalf("expected error + opaque for unterminated heredoc, got p=%+v err=%v", p, err)
	}
}

func TestShellLexNestedInterpreters(t *testing.T) {
	t.Parallel()
	// Literal sh -c is recursively lexed and NOT opaque.
	prog, err := LexShell(`bash -lc 'git status && rm -rf /tmp/foo'`)
	if err != nil {
		t.Fatalf("LexShell bash -lc failed: %v", err)
	}
	if opaque, reason := prog.HasOpaque(); opaque {
		t.Fatalf("expected literal bash -lc to be non-opaque, got %q", reason)
	}
	all := prog.AllCommands()
	if len(all) != 3 { // bash, git, rm
		t.Fatalf("expected 3 flattened commands, got %d: %+v", len(all), all)
	}
	if all[2].Args[0] != "rm" {
		t.Fatalf("expected nested rm command, got %+v", all[2])
	}

	// Dynamic sh -c "$CMD" must be opaque.
	dynProg, err := LexShell(`sh -c "$CMD"`)
	if err != nil {
		t.Fatalf("LexShell dynamic sh -c failed: %v", err)
	}
	if opaque, _ := dynProg.HasOpaque(); !opaque {
		t.Fatal("expected dynamic sh -c \"$CMD\" to be flagged opaque")
	}

	// Non-shell interpreters must be opaque.
	for _, cmd := range []string{
		`python -c "import os"`,
		`python3 -c 'print(1)'`,
		`node -e 'process.exit(0)'`,
		`ruby -e 'puts 1'`,
		`perl -e 'print 1'`,
	} {
		p, err := LexShell(cmd)
		if err != nil {
			t.Fatalf("LexShell(%q) failed: %v", cmd, err)
		}
		if opaque, _ := p.HasOpaque(); !opaque {
			t.Fatalf("expected %q to be flagged opaque", cmd)
		}
	}

	// eval with literal string is recursively lexed.
	evalProg, err := LexShell(`eval "git diff"`)
	if err != nil {
		t.Fatalf("LexShell eval failed: %v", err)
	}
	if opaque, _ := evalProg.HasOpaque(); opaque {
		t.Fatal("expected literal eval to be non-opaque")
	}
	if len(evalProg.AllCommands()) != 2 || evalProg.AllCommands()[1].Args[0] != "git" {
		t.Fatalf("expected nested git command in eval, got %+v", evalProg.AllCommands())
	}

	// xargs and exec unwrap target commands.
	xargsProg, err := LexShell(`find . | xargs -0 rm -f`)
	if err != nil {
		t.Fatalf("LexShell xargs failed: %v", err)
	}
	foundRM := false
	for _, c := range xargsProg.AllCommands() {
		if len(c.Args) > 0 && c.Args[0] == "rm" {
			foundRM = true
		}
	}
	if !foundRM {
		t.Fatalf("expected xargs to expose nested rm command, got %+v", xargsProg.AllCommands())
	}
}

func TestShellLexUnbalancedQuotesErrors(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{
		`echo 'unclosed`,
		`echo "unclosed`,
		`echo $'unclosed`,
		`echo $(unclosed`,
		"echo `unclosed",
		`echo >`,
	} {
		p, err := LexShell(bad)
		if err == nil || !p.Opaque {
			t.Fatalf("expected error + opaque for %q, got p=%+v err=%v", bad, p, err)
		}
	}
}
