package bsq

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/gofastercloud/bordersquirrel/internal/acorn"
)

const (
	bsqTeamEnvPrefix        = "BSQ_TEAM_"
	flightdeckTeamEnvPrefix = "FLIGHTDECK_TEAM_"
)

// TeamMemberMode controls whether a codified team tab is started on default
// `bsq up` or summoned on demand via `bsq up --member <name>`.
type TeamMemberMode string

const (
	TeamMemberModeAlwaysOn TeamMemberMode = "always_on"
	TeamMemberModeOnDemand TeamMemberMode = "on_demand"
)

// TeamMember defines a single codified team tab inside a project's BS-PM-<project> session.
type TeamMember struct {
	Name        string         // required tab label / role name (e.g. "app", "architect", "security", "docs")
	Dir         string         // resolved absolute working directory (after ~ expansion and relative resolution)
	RawDir      string         // original dir value from config for diagnostics
	Acorn       string         // optional --acorn <name> (e.g. "software-architect", "threat-model", "press")
	Mode        TeamMemberMode // optional launch mode ("always_on" default, or "on_demand")
	CosModel    string         // optional per-tab cos_model override
	CtoModel    string         // optional per-tab cto_model override
	WorkerModel string         // optional per-tab worker_model override
	Backend     Backend        // optional per-tab backend override ("agy" or "claude")
	YOLO        *bool          // optional per-tab yolo override (nil = inherit)
	MergePolicy MergePolicy    // optional per-tab merge_policy override
	TestCmd     string         // optional per-tab test_cmd override
}

// EffectiveMode returns TeamMemberModeAlwaysOn when m.Mode is empty, or m.Mode otherwise.
func (m TeamMember) EffectiveMode() TeamMemberMode {
	if m.Mode == "" {
		return TeamMemberModeAlwaysOn
	}
	return m.Mode
}

// TeamRoster holds the ordered team members loaded from a project or repo env file.
type TeamRoster struct {
	SourcePath string
	Members    []TeamMember
}

// AlwaysOnMembers returns only the roster members whose effective mode is
// always_on, preserving roster order.
func (r TeamRoster) AlwaysOnMembers() []TeamMember {
	out := make([]TeamMember, 0, len(r.Members))
	for _, m := range r.Members {
		if m.EffectiveMode() == TeamMemberModeAlwaysOn {
			out = append(out, m)
		}
	}
	return out
}

// LookupMember finds a roster member by name (case-insensitive, trimmed).
func (r TeamRoster) LookupMember(name string) (TeamMember, bool) {
	target := strings.TrimSpace(name)
	if target == "" {
		return TeamMember{}, false
	}
	for _, m := range r.Members {
		if strings.EqualFold(strings.TrimSpace(m.Name), target) {
			return m, true
		}
	}
	return TeamMember{}, false
}

// TeamLoadOptions configures project team roster resolution and validation.
type TeamLoadOptions struct {
	Project    string
	Workdir    string
	OrgPackDir string
	HomeDir    string              // optional test override; defaults to os.UserHomeDir()
	Getenv     func(string) string // optional test override; defaults to os.Getenv
}

// TabReconcilePlan partitions a codified roster into already-live tabs (skip)
// and missing tabs (create in roster order).
type TabReconcilePlan struct {
	Kept     []TeamMember
	ToCreate []TeamMember
}

// PaneRefreshTarget identifies a single non-agent TUI pane eligible for safe refresh.
type PaneRefreshTarget struct {
	WindowID    string
	WindowLabel string
	BlockID     string
	PaneLabel   string
	IsPMWindow  bool
}

// ProjectTeamEnvPath returns the canonical per-project team env file path
// (<XDG_CONFIG_HOME or ~/.config>/bsq/projects/<project>.env).
// Returns "" if project is empty or invalid.
func ProjectTeamEnvPath(project, homeDir string, getenv func(string) string) string {
	project = strings.TrimSpace(project)
	if project == "" || ValidateProjectName(project) != nil {
		return ""
	}
	get := resolveGetenv(getenv)
	if xdg := strings.TrimSpace(get("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "bsq", "projects", project+".env")
	}
	home := resolveTeamHomeDir(homeDir)
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".config", "bsq", "projects", project+".env")
}

// DeriveDefaultProjectName derives a valid project name from workdir's base
// directory name, sanitising unsupported characters and falling back to
// "project" so the returned name always passes ValidateProjectName.
func DeriveDefaultProjectName(workdir string) string {
	dir := strings.TrimSpace(workdir)
	if dir == "" {
		dir = "."
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "project"
	}
	base := filepath.Base(absDir)
	var b strings.Builder
	prevDash := false
	for _, r := range base {
		isAllowed := (r >= 'a' && r <= 'z') ||
			(r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') ||
			r == '.' || r == '_' || r == '-'
		if !isAllowed {
			r = '-'
		}
		if r == '-' {
			if prevDash {
				continue
			}
			prevDash = true
		} else {
			prevDash = false
		}
		b.WriteRune(r)
	}
	sanitised := strings.Trim(b.String(), "-.")
	if sanitised == "" || ValidateProjectName(sanitised) != nil {
		return "project"
	}
	return sanitised
}

// ParseTeamRosterFile parses BSQ_TEAM_<N> (and legacy FLIGHTDECK_TEAM_<N>)
// entries from an env file, resolving relative dirs against baseDir and ~
// prefixes against homeDir.
func ParseTeamRosterFile(path, baseDir, homeDir string) (TeamRoster, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return TeamRoster{}, fmt.Errorf("read team roster %s: %w", path, err)
	}

	resolvedHome := resolveTeamHomeDir(homeDir)
	if strings.TrimSpace(baseDir) == "" {
		baseDir = "."
	}
	absBaseDir, err := filepath.Abs(baseDir)
	if err != nil {
		return TeamRoster{}, fmt.Errorf("resolve base directory %q: %w", baseDir, err)
	}

	bsqEntries := make(map[int]string)
	legacyEntries := make(map[int]string)

	for lineNum, rawLine := range strings.Split(string(data), "\n") {
		key, rawVal, ok := parseEnvAssignmentLine(rawLine)
		if !ok {
			continue
		}

		var idx int
		var isLegacy bool
		switch {
		case strings.HasPrefix(key, bsqTeamEnvPrefix):
			suffix := strings.TrimPrefix(key, bsqTeamEnvPrefix)
			idx, err = parseTeamIndex(key, suffix)
			if err != nil {
				return TeamRoster{}, fmt.Errorf("%s:%d: %w", path, lineNum+1, err)
			}
			if _, exists := bsqEntries[idx]; exists {
				return TeamRoster{}, fmt.Errorf("%s:%d: duplicate %s entry", path, lineNum+1, key)
			}
		case strings.HasPrefix(key, flightdeckTeamEnvPrefix):
			suffix := strings.TrimPrefix(key, flightdeckTeamEnvPrefix)
			idx, err = parseTeamIndex(key, suffix)
			if err != nil {
				return TeamRoster{}, fmt.Errorf("%s:%d: %w", path, lineNum+1, err)
			}
			if _, exists := legacyEntries[idx]; exists {
				return TeamRoster{}, fmt.Errorf("%s:%d: duplicate %s entry", path, lineNum+1, key)
			}
			isLegacy = true
		default:
			continue
		}

		unquoted, err := unquoteOuterEnvValue(rawVal)
		if err != nil {
			return TeamRoster{}, fmt.Errorf("%s:%d (%s): %w", path, lineNum+1, key, err)
		}
		if isLegacy {
			legacyEntries[idx] = unquoted
		} else {
			bsqEntries[idx] = unquoted
		}
	}

	merged := make(map[int]string, len(bsqEntries)+len(legacyEntries))
	for idx, val := range legacyEntries {
		merged[idx] = val
	}
	for idx, val := range bsqEntries {
		merged[idx] = val
	}

	indices := make([]int, 0, len(merged))
	for idx := range merged {
		indices = append(indices, idx)
	}
	sort.Ints(indices)

	members := make([]TeamMember, 0, len(indices))
	for _, idx := range indices {
		member, err := parseTeamMemberSpec(merged[idx], absBaseDir, resolvedHome)
		if err != nil {
			return TeamRoster{}, fmt.Errorf("%s (team index %d): %w", path, idx, err)
		}
		members = append(members, member)
	}

	return TeamRoster{
		SourcePath: path,
		Members:    members,
	}, nil
}

// ValidateTeamRoster validates all members in a loaded TeamRoster.
func ValidateTeamRoster(roster TeamRoster, opts TeamLoadOptions) error {
	homeDir := resolveTeamHomeDir(opts.HomeDir)
	seenNames := make(map[string]struct{}, len(roster.Members))

	for i, m := range roster.Members {
		name := strings.TrimSpace(m.Name)
		if name == "" {
			return fmt.Errorf("team member #%d: name is required", i+1)
		}
		for _, r := range name {
			if unicode.IsControl(r) {
				return fmt.Errorf("team member %q: name cannot contain control characters", name)
			}
		}
		if strings.EqualFold(name, "pm") {
			return fmt.Errorf("team member %q: name \"pm\" is reserved for Tab 1 PM", name)
		}
		lowerName := strings.ToLower(name)
		if _, exists := seenNames[lowerName]; exists {
			return fmt.Errorf("duplicate team member name %q", name)
		}
		seenNames[lowerName] = struct{}{}

		dir := strings.TrimSpace(m.Dir)
		if dir == "" {
			return fmt.Errorf("team member %q: dir is required", name)
		}
		info, err := os.Stat(dir)
		if err != nil {
			return fmt.Errorf("team member %q: dir %q: %w", name, dir, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("team member %q: dir %q is not a directory", name, dir)
		}

		if ac := strings.TrimSpace(m.Acorn); ac != "" {
			if _, err := acorn.Load(ac, acorn.LoadOptions{
				OrgPackDir: opts.OrgPackDir,
				HomeDir:    homeDir,
				Getenv:     opts.Getenv,
			}); err != nil {
				return fmt.Errorf("team member %q: invalid acorn %q: %w", name, ac, err)
			}
		}

		if m.Backend != "" {
			if m.Backend != BackendAgy && m.Backend != BackendClaude {
				return fmt.Errorf("team member %q: backend %q is not supported for interactive Rex tabs (must be %q or %q)", name, m.Backend, BackendAgy, BackendClaude)
			}
		}

		if m.MergePolicy != "" {
			if _, err := ResolveMergePolicy(string(m.MergePolicy)); err != nil {
				return fmt.Errorf("team member %q: %w", name, err)
			}
		}

		if m.Mode != "" && m.Mode != TeamMemberModeAlwaysOn && m.Mode != TeamMemberModeOnDemand {
			return fmt.Errorf("team member %q: invalid mode %q: must be %q or %q", name, m.Mode, TeamMemberModeAlwaysOn, TeamMemberModeOnDemand)
		}
	}

	return nil
}

// LoadTeamRoster resolves, parses, and validates the team roster using
// canonical project env precedence followed by repo-local env files.
func LoadTeamRoster(opts TeamLoadOptions) (TeamRoster, error) {
	workdir := strings.TrimSpace(opts.Workdir)
	if workdir == "" {
		workdir = "."
	}
	homeDir := resolveTeamHomeDir(opts.HomeDir)

	loadFromPath := func(path string) (TeamRoster, bool, error) {
		hasEntries, err := envFileHasTeamEntries(path)
		if err != nil {
			return TeamRoster{}, false, err
		}
		if !hasEntries {
			return TeamRoster{}, false, nil
		}
		roster, err := ParseTeamRosterFile(path, workdir, homeDir)
		if err != nil {
			return TeamRoster{}, true, err
		}
		if err := ValidateTeamRoster(roster, opts); err != nil {
			return TeamRoster{}, true, err
		}
		return roster, true, nil
	}

	if projectPath := ProjectTeamEnvPath(opts.Project, homeDir, opts.Getenv); projectPath != "" {
		roster, found, err := loadFromPath(projectPath)
		if err != nil || found {
			return roster, err
		}
	}

	for _, filename := range []string{"bsq.env", ".bsq.env", ".flightdeck.env"} {
		candidate := filepath.Join(workdir, filename)
		roster, found, err := loadFromPath(candidate)
		if err != nil || found {
			return roster, err
		}
	}

	return TeamRoster{}, nil
}

// PlanTabReconciliation partitions always-on roster members into already-live
// tabs to skip and missing tabs to create in roster order. On-demand members are
// excluded from default reconciliation.
func PlanTabReconciliation(roster TeamRoster, liveWindowLabels []string) TabReconcilePlan {
	live := buildLiveWindowLabelSet(liveWindowLabels)

	var plan TabReconcilePlan
	for _, m := range roster.AlwaysOnMembers() {
		norm := strings.ToLower(strings.TrimSpace(m.Name))
		if _, ok := live[norm]; ok {
			plan.Kept = append(plan.Kept, m)
		} else {
			plan.ToCreate = append(plan.ToCreate, m)
		}
	}
	return plan
}

// PlanMemberSummon looks up memberName in roster and reports whether a tab
// with that label is already live in liveWindowLabels.
func PlanMemberSummon(roster TeamRoster, memberName string, liveWindowLabels []string) (TeamMember, bool, error) {
	trimmed := strings.TrimSpace(memberName)
	if trimmed == "" {
		return TeamMember{}, false, errors.New("member name is required")
	}
	member, ok := roster.LookupMember(trimmed)
	if !ok {
		return TeamMember{}, false, fmt.Errorf("unknown team member %q in roster", trimmed)
	}
	live := buildLiveWindowLabelSet(liveWindowLabels)
	_, alreadyLive := live[strings.ToLower(strings.TrimSpace(member.Name))]
	return member, alreadyLive, nil
}

func buildLiveWindowLabelSet(liveWindowLabels []string) map[string]struct{} {
	live := make(map[string]struct{}, len(liveWindowLabels))
	for _, label := range liveWindowLabels {
		if norm := strings.ToLower(strings.TrimSpace(label)); norm != "" {
			live[norm] = struct{}{}
		}
	}
	return live
}

// IsRefreshablePane reports whether label matches an allowlisted non-agent TUI
// pane that may be safely refreshed without interrupting agent sessions.
func IsRefreshablePane(label string) bool {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "fleet", "prs", "issues", "agents", "tests":
		return true
	default:
		return false
	}
}

// PlanNonAgentPaneRefresh collects all refresh-eligible non-agent TUI blocks
// across the given Rex view, never including orchestrator panes.
func PlanNonAgentPaneRefresh(view rexViewResponse) []PaneRefreshTarget {
	var targets []PaneRefreshTarget
	for _, win := range view.Windows {
		isPMWindow := strings.EqualFold(strings.TrimSpace(win.Label), "pm")
		if !isPMWindow {
			for _, layer := range win.Layers {
				for _, block := range layer.Blocks {
					if strings.EqualFold(strings.TrimSpace(block.Label), "fleet") ||
						strings.EqualFold(strings.TrimSpace(block.Label), "issues") {
						isPMWindow = true
						break
					}
				}
				if isPMWindow {
					break
				}
			}
		}

		for _, layer := range win.Layers {
			for _, block := range layer.Blocks {
				if !IsRefreshablePane(block.Label) {
					continue
				}
				targets = append(targets, PaneRefreshTarget{
					WindowID:    win.WindowID,
					WindowLabel: win.Label,
					BlockID:     block.BlockID,
					PaneLabel:   block.Label,
					IsPMWindow:  isPMWindow,
				})
			}
		}
	}
	return targets
}

func resolveTeamHomeDir(homeDir string) string {
	if h := strings.TrimSpace(homeDir); h != "" {
		return h
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(h)
}

func parseEnvAssignmentLine(rawLine string) (key, val string, ok bool) {
	line := strings.TrimSpace(rawLine)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", "", false
	}
	if strings.HasPrefix(line, "export ") || strings.HasPrefix(line, "export\t") {
		line = strings.TrimSpace(strings.TrimPrefix(line, "export"))
	}
	eqIdx := strings.IndexByte(line, '=')
	if eqIdx <= 0 {
		return "", "", false
	}
	key = strings.TrimSpace(line[:eqIdx])
	if key == "" {
		return "", "", false
	}
	return key, strings.TrimSpace(line[eqIdx+1:]), true
}

func envFileHasTeamEntries(path string) (bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("read %s: %w", path, err)
	}
	for _, rawLine := range strings.Split(string(data), "\n") {
		key, _, ok := parseEnvAssignmentLine(rawLine)
		if !ok {
			continue
		}
		if strings.HasPrefix(key, bsqTeamEnvPrefix) || strings.HasPrefix(key, flightdeckTeamEnvPrefix) {
			return true, nil
		}
	}
	return false, nil
}

func parseTeamIndex(fullKey, suffix string) (int, error) {
	if suffix == "" {
		return 0, fmt.Errorf("malformed team key %q: missing numeric index", fullKey)
	}
	for _, r := range suffix {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("malformed team key %q: index must be a positive integer", fullKey)
		}
	}
	idx, err := strconv.Atoi(suffix)
	if err != nil || idx <= 0 {
		return 0, fmt.Errorf("malformed team key %q: index must be >= 1", fullKey)
	}
	return idx, nil
}

func unquoteOuterEnvValue(raw string) (string, error) {
	val := strings.TrimSpace(raw)
	if len(val) < 2 {
		return val, nil
	}
	if val[0] == '\'' && val[len(val)-1] == '\'' {
		return val[1 : len(val)-1], nil
	}
	if val[0] == '"' && val[len(val)-1] == '"' {
		inner := val[1 : len(val)-1]
		var out strings.Builder
		escaped := false
		for i := 0; i < len(inner); i++ {
			c := inner[i]
			if escaped {
				switch c {
				case '"', '\\':
					out.WriteByte(c)
				default:
					out.WriteByte('\\')
					out.WriteByte(c)
				}
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			out.WriteByte(c)
		}
		if escaped {
			out.WriteByte('\\')
		}
		return out.String(), nil
	}
	return val, nil
}

func parseTeamMemberSpec(spec, absBaseDir, homeDir string) (TeamMember, error) {
	tokens, err := splitTeamSpecTokens(spec)
	if err != nil {
		return TeamMember{}, err
	}

	member := TeamMember{
		Mode: TeamMemberModeAlwaysOn,
	}
	seenKeys := make(map[string]struct{}, len(tokens))

	for _, tok := range tokens {
		eqIdx := strings.IndexByte(tok, '=')
		if eqIdx <= 0 {
			return TeamMember{}, fmt.Errorf("malformed field %q: expected key=value", tok)
		}
		key := strings.ToLower(strings.TrimSpace(tok[:eqIdx]))
		val := tok[eqIdx+1:]
		if key == "" {
			return TeamMember{}, fmt.Errorf("malformed field %q: empty key", tok)
		}
		if _, exists := seenKeys[key]; exists {
			return TeamMember{}, fmt.Errorf("duplicate field %q", key)
		}
		seenKeys[key] = struct{}{}

		switch key {
		case "name":
			member.Name = strings.TrimSpace(val)
		case "dir":
			member.RawDir = val
			member.Dir = resolveTeamMemberDir(val, absBaseDir, homeDir)
		case "acorn":
			member.Acorn = strings.TrimSpace(val)
		case "mode":
			mode, err := parseTeamMemberMode(val)
			if err != nil {
				return TeamMember{}, err
			}
			member.Mode = mode
		case "cos_model":
			member.CosModel = strings.TrimSpace(val)
		case "cto_model":
			member.CtoModel = strings.TrimSpace(val)
		case "worker_model":
			member.WorkerModel = strings.TrimSpace(val)
		case "test_cmd":
			member.TestCmd = strings.TrimSpace(val)
		case "yolo":
			b, err := parseTeamBool(val)
			if err != nil {
				return TeamMember{}, err
			}
			member.YOLO = &b
		case "backend":
			trimmed := strings.TrimSpace(val)
			if trimmed == "" {
				return TeamMember{}, errors.New("backend cannot be empty")
			}
			b, err := ResolveBackend(trimmed)
			if err != nil {
				return TeamMember{}, err
			}
			if b == BackendACP {
				return TeamMember{}, fmt.Errorf("backend %q is not supported for interactive Rex tabs (must be %q or %q)", trimmed, BackendAgy, BackendClaude)
			}
			member.Backend = b
		case "merge_policy":
			trimmed := strings.TrimSpace(val)
			if trimmed == "" {
				return TeamMember{}, errors.New("merge_policy cannot be empty")
			}
			mp, err := ResolveMergePolicy(trimmed)
			if err != nil {
				return TeamMember{}, err
			}
			member.MergePolicy = mp
		default:
			return TeamMember{}, fmt.Errorf("unknown field %q", key)
		}
	}

	return member, nil
}

func splitTeamSpecTokens(spec string) ([]string, error) {
	var tokens []string
	var cur strings.Builder
	var quote byte
	inToken := false
	escaped := false

	for i := 0; i < len(spec); i++ {
		c := spec[i]
		if escaped {
			if c == '"' || c == '\\' {
				cur.WriteByte(c)
			} else {
				cur.WriteByte('\\')
				cur.WriteByte(c)
			}
			escaped = false
			inToken = true
			continue
		}

		if quote != 0 {
			if quote == '"' && c == '\\' {
				escaped = true
				continue
			}
			if c == quote {
				quote = 0
				continue
			}
			cur.WriteByte(c)
			inToken = true
			continue
		}

		switch c {
		case '"', '\'':
			quote = c
			inToken = true
		case ' ', '\t', '\r', '\n':
			if inToken {
				tokens = append(tokens, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteByte(c)
			inToken = true
		}
	}

	if escaped {
		cur.WriteByte('\\')
	}
	if quote != 0 {
		return nil, errors.New("unterminated quote in team entry")
	}
	if inToken {
		tokens = append(tokens, cur.String())
	}
	return tokens, nil
}

func parseTeamMemberMode(raw string) (TeamMemberMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(TeamMemberModeAlwaysOn):
		return TeamMemberModeAlwaysOn, nil
	case string(TeamMemberModeOnDemand):
		return TeamMemberModeOnDemand, nil
	default:
		return "", fmt.Errorf("invalid mode %q: must be %q or %q", raw, TeamMemberModeAlwaysOn, TeamMemberModeOnDemand)
	}
}

func parseTeamBool(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "1":
		return true, nil
	case "false", "0":
		return false, nil
	default:
		return false, fmt.Errorf("invalid yolo boolean %q: must be true, false, 1, or 0", raw)
	}
}

func resolveTeamMemberDir(raw, absBaseDir, homeDir string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	expanded := trimmed
	if trimmed == "~" {
		if homeDir != "" {
			expanded = homeDir
		}
	} else if strings.HasPrefix(trimmed, "~/") || strings.HasPrefix(trimmed, "~\\") {
		if homeDir != "" {
			expanded = filepath.Join(homeDir, trimmed[2:])
		}
	}
	if filepath.IsAbs(expanded) {
		return filepath.Clean(expanded)
	}
	return filepath.Clean(filepath.Join(absBaseDir, expanded))
}
