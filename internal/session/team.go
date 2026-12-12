package session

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
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

const bsqTeamEnvPrefix = "BSQ_TEAM_"

// TeamMemberMode controls whether a codified team tab is started on default
// `bsq up` or summoned on demand via `bsq up --member <name>`.
type TeamMemberMode string

const (
	TeamMemberModeAlwaysOn TeamMemberMode = "always_on"
	TeamMemberModeOnDemand TeamMemberMode = "on_demand"
)

// TeamMember defines a single codified team tab inside a project's BS-PM-<project> session.
type TeamMember struct {
	Name, Dir, RawDir, Acorn                 string
	Mode                                     TeamMemberMode
	CosModel, CtoModel, WorkerModel, TestCmd string
	Backend                                  bsq.Backend
	YOLO                                     *bool
	MergePolicy                              bsq.MergePolicy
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

// AlwaysOnMembers returns only the roster members whose effective mode is always_on.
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
	Project, Workdir, OrgPackDir, HomeDir string
	Getenv                                func(string) string
}

// TabReconcilePlan partitions a codified roster into already-live tabs and missing tabs.
type TabReconcilePlan struct {
	Kept, ToCreate []TeamMember
}

// PaneRefreshTarget identifies a single non-agent TUI pane eligible for safe refresh.
type PaneRefreshTarget struct {
	WindowID, WindowLabel, BlockID, PaneLabel string
	IsPMWindow                                bool
}

// ProjectTeamEnvPath returns <XDG_CONFIG_HOME or ~/.config>/bsq/projects/<project>.env.
func ProjectTeamEnvPath(project, homeDir string, getenv func(string) string) string {
	project = strings.TrimSpace(project)
	if project == "" || bsq.ValidateProjectName(project) != nil {
		return ""
	}
	get := bsq.ResolveGetenv(getenv)
	if xdg := strings.TrimSpace(get("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "bsq", "projects", project+".env")
	}
	if home := resolveTeamHomeDir(homeDir); home != "" {
		return filepath.Join(home, ".config", "bsq", "projects", project+".env")
	}
	return ""
}

// DeriveDefaultProjectName derives a valid project name from workdir's base directory name.
func DeriveDefaultProjectName(workdir string) string {
	absDir, err := filepath.Abs(defaultStr(workdir, "."))
	if err != nil {
		return "project"
	}
	var b strings.Builder
	prevDash := false
	for _, r := range filepath.Base(absDir) {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-') {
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
	if sanitised == "" || bsq.ValidateProjectName(sanitised) != nil {
		return "project"
	}
	return sanitised
}

// ParseTeamRosterFile parses BSQ_TEAM_<N> entries from an env file.
func ParseTeamRosterFile(path, baseDir, homeDir string) (TeamRoster, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return TeamRoster{}, fmt.Errorf("read team roster %s: %w", path, err)
	}
	resolvedHome := resolveTeamHomeDir(homeDir)
	absBaseDir, err := filepath.Abs(defaultStr(baseDir, "."))
	if err != nil {
		return TeamRoster{}, fmt.Errorf("resolve base directory %q: %w", baseDir, err)
	}

	entries := make(map[int]string)
	for lineNum, rawLine := range strings.Split(string(data), "\n") {
		key, rawVal, ok := parseEnvAssignmentLine(rawLine)
		if !ok || !strings.HasPrefix(key, bsqTeamEnvPrefix) {
			continue
		}
		idx, err := parseTeamIndex(key, strings.TrimPrefix(key, bsqTeamEnvPrefix))
		if err != nil {
			return TeamRoster{}, fmt.Errorf("%s:%d: %w", path, lineNum+1, err)
		}
		if _, exists := entries[idx]; exists {
			return TeamRoster{}, fmt.Errorf("%s:%d: duplicate %s entry", path, lineNum+1, key)
		}
		unquoted, err := unquoteOuterEnvValue(rawVal)
		if err != nil {
			return TeamRoster{}, fmt.Errorf("%s:%d (%s): %w", path, lineNum+1, key, err)
		}
		entries[idx] = unquoted
	}

	indices := make([]int, 0, len(entries))
	for idx := range entries {
		indices = append(indices, idx)
	}
	sort.Ints(indices)

	members := make([]TeamMember, 0, len(indices))
	for _, idx := range indices {
		member, err := parseTeamMemberSpec(entries[idx], absBaseDir, resolvedHome)
		if err != nil {
			return TeamRoster{}, fmt.Errorf("%s (team index %d): %w", path, idx, err)
		}
		members = append(members, member)
	}
	return TeamRoster{SourcePath: path, Members: members}, nil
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
			if _, err := acorn.Load(ac, acorn.LoadOptions{OrgPackDir: opts.OrgPackDir, HomeDir: homeDir, Getenv: opts.Getenv}); err != nil {
				return fmt.Errorf("team member %q: invalid acorn %q: %w", name, ac, err)
			}
		}
		if m.Backend != "" && m.Backend != bsq.BackendAgy && m.Backend != bsq.BackendClaude {
			return fmt.Errorf("team member %q: backend %q is not supported for interactive Rex tabs (must be %q or %q)", name, m.Backend, bsq.BackendAgy, bsq.BackendClaude)
		}
		if m.MergePolicy != "" {
			if _, err := bsq.ResolveMergePolicy(string(m.MergePolicy)); err != nil {
				return fmt.Errorf("team member %q: %w", name, err)
			}
		}
		if m.Mode != "" && m.Mode != TeamMemberModeAlwaysOn && m.Mode != TeamMemberModeOnDemand {
			return fmt.Errorf("team member %q: invalid mode %q: must be %q or %q", name, m.Mode, TeamMemberModeAlwaysOn, TeamMemberModeOnDemand)
		}
	}
	return nil
}

// LoadTeamRoster resolves, parses, and validates the team roster.
func LoadTeamRoster(opts TeamLoadOptions) (TeamRoster, error) {
	workdir := defaultStr(opts.Workdir, ".")
	homeDir := resolveTeamHomeDir(opts.HomeDir)

	loadFromPath := func(path string) (TeamRoster, bool, error) {
		hasEntries, err := envFileHasTeamEntries(path)
		if err != nil || !hasEntries {
			return TeamRoster{}, false, err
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

	var candidates []string
	if projectPath := ProjectTeamEnvPath(opts.Project, homeDir, opts.Getenv); projectPath != "" {
		candidates = append(candidates, projectPath)
	}
	candidates = append(candidates, filepath.Join(workdir, "bsq.env"), filepath.Join(workdir, ".bsq.env"))
	for _, c := range candidates {
		if roster, found, err := loadFromPath(c); err != nil || found {
			return roster, err
		}
	}
	return TeamRoster{}, nil
}

// PlanTabReconciliation partitions always-on roster members into Kept and ToCreate.
func PlanTabReconciliation(roster TeamRoster, liveWindowLabels []string) TabReconcilePlan {
	live := buildLiveWindowLabelSet(liveWindowLabels)
	var plan TabReconcilePlan
	for _, m := range roster.AlwaysOnMembers() {
		if _, ok := live[strings.ToLower(strings.TrimSpace(m.Name))]; ok {
			plan.Kept = append(plan.Kept, m)
		} else {
			plan.ToCreate = append(plan.ToCreate, m)
		}
	}
	return plan
}

// PlanMemberSummon looks up memberName in roster and reports whether it is already live.
func PlanMemberSummon(roster TeamRoster, memberName string, liveWindowLabels []string) (TeamMember, bool, error) {
	trimmed := strings.TrimSpace(memberName)
	if trimmed == "" {
		return TeamMember{}, false, errors.New("member name is required")
	}
	member, ok := roster.LookupMember(trimmed)
	if !ok {
		return TeamMember{}, false, fmt.Errorf("unknown team member %q in roster", trimmed)
	}
	_, alreadyLive := buildLiveWindowLabelSet(liveWindowLabels)[strings.ToLower(strings.TrimSpace(member.Name))]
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

// IsRefreshablePane reports whether label matches an allowlisted non-agent TUI pane.
func IsRefreshablePane(label string) bool {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "fleet", "prs", "issues", "agents", "tests":
		return true
	}
	return false
}

// PlanNonAgentPaneRefresh collects all refresh-eligible non-agent TUI blocks.
func PlanNonAgentPaneRefresh(view bsq.RexViewResponse) []PaneRefreshTarget {
	var targets []PaneRefreshTarget
	for _, win := range view.Windows {
		isPMWindow := strings.EqualFold(strings.TrimSpace(win.Label), "pm")
		for _, layer := range win.Layers {
			for _, block := range layer.Blocks {
				if l := strings.ToLower(strings.TrimSpace(block.Label)); l == "fleet" || l == "issues" {
					isPMWindow = true
				}
			}
		}
		for _, layer := range win.Layers {
			for _, block := range layer.Blocks {
				if IsRefreshablePane(block.Label) {
					targets = append(targets, PaneRefreshTarget{
						WindowID: win.WindowID, WindowLabel: win.Label,
						BlockID: block.BlockID, PaneLabel: block.Label, IsPMWindow: isPMWindow,
					})
				}
			}
		}
	}
	return targets
}

func resolveTeamHomeDir(homeDir string) string { return resolveHomeDir(homeDir) }

func parseEnvAssignmentLine(rawLine string) (key, val string, ok bool) {
	line := strings.TrimSpace(rawLine)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", "", false
	}
	if strings.HasPrefix(line, "export ") || strings.HasPrefix(line, "export\t") {
		line = strings.TrimSpace(strings.TrimPrefix(line, "export"))
	}
	k, v, found := strings.Cut(line, "=")
	k = strings.TrimSpace(k)
	if !found || k == "" {
		return "", "", false
	}
	return k, strings.TrimSpace(v), true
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
		if key, _, ok := parseEnvAssignmentLine(rawLine); ok && strings.HasPrefix(key, bsqTeamEnvPrefix) {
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
				if c != '"' && c != '\\' {
					out.WriteByte('\\')
				}
				out.WriteByte(c)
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
	member := TeamMember{Mode: TeamMemberModeAlwaysOn}
	strFields := map[string]*string{
		"name": &member.Name, "acorn": &member.Acorn,
		"cos_model": &member.CosModel, "cto_model": &member.CtoModel,
		"worker_model": &member.WorkerModel, "test_cmd": &member.TestCmd,
	}
	seenKeys := make(map[string]struct{}, len(tokens))

	for _, tok := range tokens {
		rawKey, val, ok := strings.Cut(tok, "=")
		key := strings.ToLower(strings.TrimSpace(rawKey))
		if !ok || key == "" {
			return TeamMember{}, fmt.Errorf("malformed field %q: expected key=value", tok)
		}
		if _, exists := seenKeys[key]; exists {
			return TeamMember{}, fmt.Errorf("duplicate field %q", key)
		}
		seenKeys[key] = struct{}{}

		if dst := strFields[key]; dst != nil {
			*dst = strings.TrimSpace(val)
			continue
		}
		switch key {
		case "dir":
			member.RawDir = val
			member.Dir = resolveTeamMemberDir(val, absBaseDir, homeDir)
		case "mode":
			if member.Mode, err = parseTeamMemberMode(val); err != nil {
				return TeamMember{}, err
			}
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
			b, err := bsq.ResolveBackend(trimmed)
			if err != nil {
				return TeamMember{}, err
			}
			if b == bsq.BackendACP {
				return TeamMember{}, fmt.Errorf("backend %q is not supported for interactive Rex tabs (must be %q or %q)", trimmed, bsq.BackendAgy, bsq.BackendClaude)
			}
			member.Backend = b
		case "merge_policy":
			trimmed := strings.TrimSpace(val)
			if trimmed == "" {
				return TeamMember{}, errors.New("merge_policy cannot be empty")
			}
			if member.MergePolicy, err = bsq.ResolveMergePolicy(trimmed); err != nil {
				return TeamMember{}, err
			}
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
	inToken, escaped := false, false

	for i := 0; i < len(spec); i++ {
		c := spec[i]
		if escaped {
			if c != '"' && c != '\\' {
				cur.WriteByte('\\')
			}
			cur.WriteByte(c)
			escaped, inToken = false, true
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
			quote, inToken = c, true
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
	if trimmed == "~" && homeDir != "" {
		expanded = homeDir
	} else if (strings.HasPrefix(trimmed, "~/") || strings.HasPrefix(trimmed, "~\\")) && homeDir != "" {
		expanded = filepath.Join(homeDir, trimmed[2:])
	}
	if filepath.IsAbs(expanded) {
		return filepath.Clean(expanded)
	}
	return filepath.Clean(filepath.Join(absBaseDir, expanded))
}
