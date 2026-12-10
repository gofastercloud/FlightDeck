package flightdeck

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
)

// Redirection represents a shell I/O redirection or heredoc.
type Redirection struct {
	Op     string
	FD     string
	Target string
	IsDup  bool
}

// ShellCommand represents a single simple command in a parsed shell program.
type ShellCommand struct {
	Args         []string
	EnvAssigns   []string
	Redirections []Redirection
	Subshells    []ShellProgram
	Opaque       bool
	OpaqueReason string
	Separator    string
	argDynamic   []bool
}

// ShellProgram is the result of lexing a shell command string.
type ShellProgram struct {
	Raw          string
	Commands     []ShellCommand
	Opaque       bool
	OpaqueReason string
}

// AllCommands returns a flattened slice of all ShellCommands in the program,
// including commands inside subshells and recursively lexed nested interpreters.
func (p ShellProgram) AllCommands() []ShellCommand {
	var out []ShellCommand
	var walk func(prog ShellProgram)
	walk = func(prog ShellProgram) {
		for _, cmd := range prog.Commands {
			out = append(out, cmd)
			for _, sub := range cmd.Subshells {
				walk(sub)
			}
		}
	}
	walk(p)
	return out
}

// HasOpaque reports whether the program or any nested command/subshell is opaque.
func (p ShellProgram) HasOpaque() (bool, string) {
	if p.Opaque {
		return true, p.OpaqueReason
	}
	for _, cmd := range p.AllCommands() {
		if cmd.Opaque {
			return true, cmd.OpaqueReason
		}
	}
	return false, ""
}

type lexWord struct {
	text    string
	dynamic bool // true if word contained unquoted or double-quoted $VAR expansion
}

type pendingHeredoc struct {
	delim     string
	stripTabs bool
	quoted    bool
}

// LexShell tokenises a shell command string using a pure-Go state machine.
// It tracks single/double/ANSI-C quotes, backslash escapes, command separators,
// redirections, subshells ($(...), `...`, <(...), >(...)), heredocs (<<, <<-),
// and nested interpreters (sh -c, bash -c, zsh -c, dash -c, python -c, node -e,
// ruby -e, perl -e, eval, exec, xargs).
func LexShell(command string) (ShellProgram, error) {
	return lexShellDepth(command, 0)
}

const maxShellLexDepth = 8

func lexShellDepth(command string, depth int) (ShellProgram, error) {
	prog := ShellProgram{Raw: command}
	if depth > maxShellLexDepth {
		prog.Opaque = true
		prog.OpaqueReason = "nested shell recursion limit exceeded"
		return prog, fmt.Errorf("%s", prog.OpaqueReason)
	}

	var cur ShellCommand
	var pendingHeredocs []pendingHeredoc

	flushCmd := func(sep string) {
		cur.Separator = sep
		if len(cur.Args) > 0 || len(cur.EnvAssigns) > 0 || len(cur.Redirections) > 0 || len(cur.Subshells) > 0 || cur.Opaque {
			inspectNestedInterpreter(&cur, depth)
			prog.Commands = append(prog.Commands, cur)
		}
		cur = ShellCommand{}
	}

	n := len(command)
	i := 0

	skipSpaces := func() {
		for i < n && (command[i] == ' ' || command[i] == '\t') {
			i++
		}
	}

	consumeHeredocs := func() error {
		for _, hd := range pendingHeredocs {
			found := false
			for i < n {
				lineStart := i
				nl := strings.IndexByte(command[i:], '\n')
				var line string
				if nl == -1 {
					line = command[lineStart:]
					i = n
				} else {
					line = command[lineStart : lineStart+nl]
					i = lineStart + nl + 1
				}
				checkLine := strings.TrimSuffix(line, "\r")
				if hd.stripTabs {
					checkLine = strings.TrimLeft(checkLine, "\t")
				}
				if checkLine == hd.delim {
					found = true
					break
				}
				if !hd.quoted {
					// Scan unquoted heredoc body for $(...) or `...` subshells.
					if err := scanTextForSubshells(line, &cur.Subshells, depth); err != nil {
						return err
					}
				}
			}
			if !found {
				return fmt.Errorf("unterminated heredoc %q", hd.delim)
			}
		}
		pendingHeredocs = nil
		return nil
	}

	readWord := func() (lexWord, bool, error) {
		var sb strings.Builder
		var w lexWord
		quoted := false
		start := i

		for i < n {
			ch := command[i]
			if isWordBreak(ch) {
				break
			}
			switch ch {
			case '\\':
				if i+1 < n {
					if command[i+1] == '\n' {
						i += 2
						continue
					}
					sb.WriteByte(command[i+1])
					i += 2
				} else {
					prog.Opaque = true
					prog.OpaqueReason = "trailing backslash"
					return w, quoted, fmt.Errorf("%s", prog.OpaqueReason)
				}
			case '\'':
				quoted = true
				i++
				closed := false
				for i < n {
					if command[i] == '\'' {
						i++
						closed = true
						break
					}
					sb.WriteByte(command[i])
					i++
				}
				if !closed {
					return w, quoted, fmt.Errorf("unclosed single quote")
				}
			case '"':
				quoted = true
				i++
				closed := false
				for i < n {
					c := command[i]
					if c == '"' {
						i++
						closed = true
						break
					}
					if c == '\\' && i+1 < n {
						next := command[i+1]
						if next == '\n' {
							i += 2
							continue
						}
						if next == '"' || next == '\\' || next == '$' || next == '`' {
							sb.WriteByte(next)
							i += 2
							continue
						}
					}
					if c == '$' {
						if i+1 < n && command[i+1] == '(' {
							if i+2 < n && command[i+2] == '(' {
								end, err := scanBalancedParens(command, i+3, 2)
								if err != nil {
									return w, quoted, err
								}
								w.dynamic = true
								sb.WriteString(command[i:end])
								i = end
								continue
							}
							end, err := scanBalancedParens(command, i+2, 1)
							if err != nil {
								return w, quoted, err
							}
							inner := command[i+2 : end-1]
							sub, err := lexShellDepth(inner, depth+1)
							if err != nil {
								return w, quoted, err
							}
							cur.Subshells = append(cur.Subshells, sub)
							w.dynamic = true
							sb.WriteString(command[i:end])
							i = end
							continue
						}
						w.dynamic = true
					}
					if c == '`' {
						end, inner, err := scanBacktick(command, i+1)
						if err != nil {
							return w, quoted, err
						}
						sub, err := lexShellDepth(inner, depth+1)
						if err != nil {
							return w, quoted, err
						}
						cur.Subshells = append(cur.Subshells, sub)
						w.dynamic = true
						sb.WriteString(command[i:end])
						i = end
						continue
					}
					sb.WriteByte(c)
					i++
				}
				if !closed {
					return w, quoted, fmt.Errorf("unclosed double quote")
				}
			case '$':
				if i+1 < n && command[i+1] == '\'' {
					// ANSI-C quoting $'...'
					quoted = true
					i += 2
					closed := false
					for i < n {
						c := command[i]
						if c == '\'' {
							i++
							closed = true
							break
						}
						if c == '\\' && i+1 < n {
							sb.WriteByte(command[i+1])
							i += 2
							continue
						}
						sb.WriteByte(c)
						i++
					}
					if !closed {
						return w, quoted, fmt.Errorf("unclosed $'...' quote")
					}
					continue
				}
				if i+1 < n && command[i+1] == '(' {
					if i+2 < n && command[i+2] == '(' {
						end, err := scanBalancedParens(command, i+3, 2)
						if err != nil {
							return w, quoted, err
						}
						w.dynamic = true
						sb.WriteString(command[i:end])
						i = end
						continue
					}
					end, err := scanBalancedParens(command, i+2, 1)
					if err != nil {
						return w, quoted, err
					}
					inner := command[i+2 : end-1]
					sub, err := lexShellDepth(inner, depth+1)
					if err != nil {
						return w, quoted, err
					}
					cur.Subshells = append(cur.Subshells, sub)
					w.dynamic = true
					sb.WriteString(command[i:end])
					i = end
					continue
				}
				w.dynamic = true
				sb.WriteByte('$')
				i++
			case '`':
				end, inner, err := scanBacktick(command, i+1)
				if err != nil {
					return w, quoted, err
				}
				sub, err := lexShellDepth(inner, depth+1)
				if err != nil {
					return w, quoted, err
				}
				cur.Subshells = append(cur.Subshells, sub)
				w.dynamic = true
				sb.WriteString(command[i:end])
				i = end
			default:
				if (ch == '<' || ch == '>') && i+1 < n && command[i+1] == '(' && sb.Len() == 0 {
					// Process substitution <(...) or >(...)
					end, err := scanBalancedParens(command, i+2, 1)
					if err != nil {
						return w, quoted, err
					}
					inner := command[i+2 : end-1]
					sub, err := lexShellDepth(inner, depth+1)
					if err != nil {
						return w, quoted, err
					}
					cur.Subshells = append(cur.Subshells, sub)
					w.dynamic = true
					sb.WriteString(command[i:end])
					i = end
					continue
				}
				if (ch == '>' || ch == '<') && i == start {
					return w, quoted, nil
				}
				if ch == '>' || ch == '<' {
					// Stop word before unquoted redirection operator.
					w.text = sb.String()
					return w, quoted, nil
				}
				sb.WriteByte(ch)
				i++
			}
		}

		w.text = sb.String()
		return w, quoted, nil
	}

	for i < n {
		skipSpaces()
		if i >= n {
			break
		}
		ch := command[i]

		// Comments
		if ch == '#' {
			for i < n && command[i] != '\n' {
				i++
			}
			continue
		}

		// Newline / command separators
		if ch == '\n' {
			i++
			flushCmd("\n")
			if len(pendingHeredocs) > 0 {
				if err := consumeHeredocs(); err != nil {
					prog.Opaque = true
					prog.OpaqueReason = err.Error()
					return prog, err
				}
			}
			continue
		}
		if ch == ';' {
			if i+1 < n && command[i+1] == ';' {
				i += 2
				flushCmd(";;")
			} else {
				i++
				flushCmd(";")
			}
			continue
		}
		if ch == '&' {
			if i+1 < n && command[i+1] == '&' {
				i += 2
				flushCmd("&&")
				continue
			}
			if i+1 < n && command[i+1] == '>' {
				op := "&>"
				i += 2
				if i < n && command[i] == '>' {
					op = "&>>"
					i++
				}
				skipSpaces()
				target, _, err := readWord()
				if err != nil {
					prog.Opaque = true
					prog.OpaqueReason = err.Error()
					return prog, err
				}
				if target.text == "" {
					prog.Opaque = true
					prog.OpaqueReason = fmt.Sprintf("missing target for redirection %s", op)
					return prog, fmt.Errorf("%s", prog.OpaqueReason)
				}
				cur.Redirections = append(cur.Redirections, Redirection{Op: op, Target: target.text})
				continue
			}
			i++
			flushCmd("&")
			continue
		}
		if ch == '|' {
			if i+1 < n && command[i+1] == '|' {
				i += 2
				flushCmd("||")
				continue
			}
			if i+1 < n && command[i+1] == '&' {
				i += 2
				flushCmd("|&")
				continue
			}
			i++
			flushCmd("|")
			continue
		}

		// Grouping parens ( ... )
		if ch == '(' {
			end, err := scanBalancedParens(command, i+1, 1)
			if err != nil {
				prog.Opaque = true
				prog.OpaqueReason = err.Error()
				return prog, err
			}
			inner := command[i+1 : end-1]
			sub, err := lexShellDepth(inner, depth+1)
			if err != nil {
				prog.Opaque = true
				prog.OpaqueReason = err.Error()
				return prog, err
			}
			cur.Subshells = append(cur.Subshells, sub)
			i = end
			continue
		}

		// Process substitution <(...) or >(...) at token start
		if (ch == '<' || ch == '>') && i+1 < n && command[i+1] == '(' {
			w, _, err := readWord()
			if err != nil {
				prog.Opaque = true
				prog.OpaqueReason = err.Error()
				return prog, err
			}
			cur.Args = append(cur.Args, w.text)
			cur.argDynamic = append(cur.argDynamic, w.dynamic)
			continue
		}

		// Check for FD-prefixed or plain redirections: [0-9]*(>|>>|>||<>|>&|<|<<|<<-|<&)
		if fd, op, ok := matchRedirection(command, i); ok {
			i += len(fd) + len(op)
			if op == ">&" || op == "<&" {
				skipSpaces()
				target, _, err := readWord()
				if err != nil {
					prog.Opaque = true
					prog.OpaqueReason = err.Error()
					return prog, err
				}
				cur.Redirections = append(cur.Redirections, Redirection{
					Op:     op,
					FD:     fd,
					Target: target.text,
					IsDup:  true,
				})
				continue
			}
			if op == "<<" || op == "<<-" {
				skipSpaces()
				delim, quoted, err := readWord()
				if err != nil {
					prog.Opaque = true
					prog.OpaqueReason = err.Error()
					return prog, err
				}
				if delim.text == "" {
					prog.Opaque = true
					prog.OpaqueReason = fmt.Sprintf("missing delimiter for heredoc %s", op)
					return prog, fmt.Errorf("%s", prog.OpaqueReason)
				}
				cur.Redirections = append(cur.Redirections, Redirection{
					Op:     op,
					FD:     fd,
					Target: delim.text,
				})
				pendingHeredocs = append(pendingHeredocs, pendingHeredoc{
					delim:     delim.text,
					stripTabs: op == "<<-",
					quoted:    quoted,
				})
				continue
			}

			skipSpaces()
			target, _, err := readWord()
			if err != nil {
				prog.Opaque = true
				prog.OpaqueReason = err.Error()
				return prog, err
			}
			if target.text == "" {
				prog.Opaque = true
				prog.OpaqueReason = fmt.Sprintf("missing target for redirection %s", op)
				return prog, fmt.Errorf("%s", prog.OpaqueReason)
			}
			cur.Redirections = append(cur.Redirections, Redirection{
				Op:     op,
				FD:     fd,
				Target: target.text,
			})
			continue
		}

		// Regular word
		w, _, err := readWord()
		if err != nil {
			prog.Opaque = true
			prog.OpaqueReason = err.Error()
			return prog, err
		}
		if len(cur.Args) == 0 && isEnvAssign(w.text) {
			cur.EnvAssigns = append(cur.EnvAssigns, w.text)
			continue
		}
		cur.Args = append(cur.Args, w.text)
		cur.argDynamic = append(cur.argDynamic, w.dynamic)
	}

	flushCmd("")
	if len(pendingHeredocs) > 0 {
		err := fmt.Errorf("unterminated heredoc %q", pendingHeredocs[0].delim)
		prog.Opaque = true
		prog.OpaqueReason = err.Error()
		return prog, err
	}
	return prog, nil
}

func isWordBreak(ch byte) bool {
	switch ch {
	case ' ', '\t', '\n', ';', '&', '|':
		return true
	default:
		return false
	}
}

func matchRedirection(s string, pos int) (fd string, op string, ok bool) {
	n := len(s)
	j := pos
	for j < n && s[j] >= '0' && s[j] <= '9' {
		j++
	}
	if j >= n {
		return "", "", false
	}
	fd = s[pos:j]
	rest := s[j:]
	switch {
	case strings.HasPrefix(rest, "<<-"):
		return fd, "<<-", true
	case strings.HasPrefix(rest, "<<"):
		return fd, "<<", true
	case strings.HasPrefix(rest, ">>"):
		return fd, ">>", true
	case strings.HasPrefix(rest, ">|"):
		return fd, ">|", true
	case strings.HasPrefix(rest, "<>"):
		return fd, "<>", true
	case strings.HasPrefix(rest, ">&"):
		return fd, ">&", true
	case strings.HasPrefix(rest, "<&"):
		return fd, "<&", true
	case strings.HasPrefix(rest, ">"):
		return fd, ">", true
	case strings.HasPrefix(rest, "<"):
		return fd, "<", true
	default:
		return "", "", false
	}
}

func isEnvAssign(word string) bool {
	eq := strings.IndexByte(word, '=')
	if eq <= 0 {
		return false
	}
	name := word[:eq]
	for idx, r := range name {
		if idx == 0 {
			if !unicode.IsLetter(r) && r != '_' {
				return false
			}
		} else if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' {
			return false
		}
	}
	return true
}

func scanBalancedParens(s string, start int, openCount int) (int, error) {
	n := len(s)
	i := start
	depth := openCount
	for i < n {
		ch := s[i]
		switch ch {
		case '\\':
			if i+1 < n {
				i += 2
			} else {
				return 0, fmt.Errorf("trailing backslash in subshell")
			}
		case '\'':
			i++
			closed := false
			for i < n {
				if s[i] == '\'' {
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return 0, fmt.Errorf("unclosed single quote in subshell")
			}
		case '"':
			i++
			closed := false
			for i < n {
				if s[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if s[i] == '"' {
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return 0, fmt.Errorf("unclosed double quote in subshell")
			}
		case '(':
			depth++
			i++
		case ')':
			depth--
			i++
			if depth == 0 {
				return i, nil
			}
		default:
			i++
		}
	}
	return 0, fmt.Errorf("unbalanced parentheses in subshell")
}

func scanBacktick(s string, start int) (int, string, error) {
	n := len(s)
	var sb strings.Builder
	i := start
	for i < n {
		ch := s[i]
		if ch == '\\' && i+1 < n {
			next := s[i+1]
			if next == '`' || next == '\\' || next == '$' {
				sb.WriteByte(next)
				i += 2
				continue
			}
		}
		if ch == '`' {
			return i + 1, sb.String(), nil
		}
		sb.WriteByte(ch)
		i++
	}
	return 0, "", fmt.Errorf("unclosed backtick subshell")
}

func scanTextForSubshells(text string, out *[]ShellProgram, depth int) error {
	n := len(text)
	for i := 0; i < n; i++ {
		if text[i] == '\\' && i+1 < n {
			i++
			continue
		}
		if text[i] == '$' && i+1 < n && text[i+1] == '(' {
			if i+2 < n && text[i+2] == '(' {
				end, err := scanBalancedParens(text, i+3, 2)
				if err != nil {
					return err
				}
				i = end - 1
				continue
			}
			end, err := scanBalancedParens(text, i+2, 1)
			if err != nil {
				return err
			}
			sub, err := lexShellDepth(text[i+2:end-1], depth+1)
			if err != nil {
				return err
			}
			*out = append(*out, sub)
			i = end - 1
			continue
		}
		if text[i] == '`' {
			end, inner, err := scanBacktick(text, i+1)
			if err != nil {
				return err
			}
			sub, err := lexShellDepth(inner, depth+1)
			if err != nil {
				return err
			}
			*out = append(*out, sub)
			i = end - 1
		}
	}
	return nil
}

func inspectNestedInterpreter(cmd *ShellCommand, depth int) {
	if len(cmd.Args) == 0 {
		return
	}
	idx := 0
	// Unwrap `env` prefix if present.
	if filepath.Base(cmd.Args[0]) == "env" {
		idx = 1
		for idx < len(cmd.Args) {
			arg := cmd.Args[idx]
			if arg == "-i" || arg == "--ignore-environment" || arg == "-0" || arg == "--null" {
				idx++
				continue
			}
			if (arg == "-u" || arg == "--unset" || arg == "-C" || arg == "--chdir") && idx+1 < len(cmd.Args) {
				idx += 2
				continue
			}
			if isEnvAssign(arg) {
				idx++
				continue
			}
			break
		}
		if idx >= len(cmd.Args) {
			return
		}
	}

	bin := filepath.Base(cmd.Args[idx])
	switch bin {
	case "sh", "bash", "zsh", "dash", "ash", "ksh":
		for j := idx + 1; j < len(cmd.Args); j++ {
			arg := cmd.Args[j]
			if arg == "--" {
				break
			}
			if isShellCFlag(arg) {
				if j+1 >= len(cmd.Args) {
					cmd.Opaque = true
					cmd.OpaqueReason = fmt.Sprintf("%s %s missing command string", bin, arg)
					return
				}
				if j+1 < len(cmd.argDynamic) && cmd.argDynamic[j+1] {
					cmd.Opaque = true
					cmd.OpaqueReason = fmt.Sprintf("opaque dynamic %s %s command", bin, arg)
					return
				}
				sub, err := lexShellDepth(cmd.Args[j+1], depth+1)
				if err != nil {
					cmd.Opaque = true
					cmd.OpaqueReason = fmt.Sprintf("unparseable %s %s command: %v", bin, arg, err)
					return
				}
				cmd.Subshells = append(cmd.Subshells, sub)
				return
			}
		}

	case "python", "python2", "python3":
		for j := idx + 1; j < len(cmd.Args); j++ {
			if cmd.Args[j] == "-c" || strings.HasPrefix(cmd.Args[j], "-c") {
				cmd.Opaque = true
				cmd.OpaqueReason = fmt.Sprintf("opaque non-shell interpreter %s -c", bin)
				return
			}
		}

	case "node", "nodejs", "ruby", "perl":
		for j := idx + 1; j < len(cmd.Args); j++ {
			if cmd.Args[j] == "-e" || cmd.Args[j] == "--eval" {
				cmd.Opaque = true
				cmd.OpaqueReason = fmt.Sprintf("opaque non-shell interpreter %s %s", bin, cmd.Args[j])
				return
			}
		}

	case "eval":
		if idx+1 >= len(cmd.Args) {
			return
		}
		for j := idx + 1; j < len(cmd.Args); j++ {
			if j < len(cmd.argDynamic) && cmd.argDynamic[j] {
				cmd.Opaque = true
				cmd.OpaqueReason = "opaque dynamic eval command"
				return
			}
		}
		joined := strings.Join(cmd.Args[idx+1:], " ")
		sub, err := lexShellDepth(joined, depth+1)
		if err != nil {
			cmd.Opaque = true
			cmd.OpaqueReason = fmt.Sprintf("unparseable eval command: %v", err)
			return
		}
		cmd.Subshells = append(cmd.Subshells, sub)

	case "exec":
		j := idx + 1
		for j < len(cmd.Args) {
			arg := cmd.Args[j]
			if arg == "-c" || arg == "-l" {
				j++
				continue
			}
			if arg == "-a" && j+1 < len(cmd.Args) {
				j += 2
				continue
			}
			break
		}
		if j >= len(cmd.Args) {
			return
		}
		subCmd := ShellCommand{
			Args:       append([]string(nil), cmd.Args[j:]...),
			argDynamic: append([]bool(nil), cmd.argDynamic[j:]...),
		}
		inspectNestedInterpreter(&subCmd, depth+1)
		cmd.Subshells = append(cmd.Subshells, ShellProgram{Commands: []ShellCommand{subCmd}})

	case "xargs":
		j := idx + 1
		for j < len(cmd.Args) {
			arg := cmd.Args[j]
			if arg == "--" {
				j++
				break
			}
			if !strings.HasPrefix(arg, "-") {
				break
			}
			// Flags that consume the next argument.
			if (arg == "-I" || arg == "-n" || arg == "-P" || arg == "-L" || arg == "-d" || arg == "-E" || arg == "-s" || arg == "-a") && j+1 < len(cmd.Args) {
				j += 2
				continue
			}
			j++
		}
		if j < len(cmd.Args) {
			subCmd := ShellCommand{
				Args:       append([]string(nil), cmd.Args[j:]...),
				argDynamic: append([]bool(nil), cmd.argDynamic[j:]...),
			}
			inspectNestedInterpreter(&subCmd, depth+1)
			cmd.Subshells = append(cmd.Subshells, ShellProgram{Commands: []ShellCommand{subCmd}})
		}
	}
}

func isShellCFlag(arg string) bool {
	if arg == "-c" {
		return true
	}
	if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && len(arg) > 2 {
		return strings.ContainsRune(arg[1:], 'c')
	}
	return false
}
