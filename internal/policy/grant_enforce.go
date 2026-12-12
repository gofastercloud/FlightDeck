package policy

import (
	"fmt"
	"path/filepath"
	"strings"
)

// IsMCPTool reports whether toolName identifies an MCP server tool invocation.
func IsMCPTool(toolName string) bool {
	lower := strings.ToLower(strings.TrimSpace(toolName))
	return strings.HasPrefix(lower, "mcp__") ||
		strings.HasPrefix(lower, "mcp_") ||
		strings.HasPrefix(lower, "mcp:")
}

func checkGrantToolAllowlist(req PolicyRequest) error {
	if req.Grant == nil {
		return nil
	}
	tool := strings.TrimSpace(req.ToolName)
	if tool == "" {
		return nil
	}
	if IsMCPTool(tool) {
		if len(req.Grant.AllowedMCPTools) > 0 {
			if !matchesAnyToolPattern(req.Grant.AllowedMCPTools, tool) {
				return fmt.Errorf("MCP tool %q is not in grant allowed_mcp_tools", tool)
			}
			return nil
		}
		if len(req.Grant.AllowedTools) > 0 {
			if !matchesAnyToolPattern(req.Grant.AllowedTools, tool) {
				return fmt.Errorf("MCP tool %q is not in grant allowed_tools", tool)
			}
		}
		return nil
	}
	if len(req.Grant.AllowedTools) > 0 {
		if !matchesAnyToolPattern(req.Grant.AllowedTools, tool) {
			return fmt.Errorf("tool %q is not in grant allowed_tools", tool)
		}
	}
	return nil
}

func checkGrantBinaryAllowlist(cmd ShellCommand, grant *WorktreeGrant) error {
	if grant == nil || len(grant.AllowedBinaries) == 0 || len(cmd.Args) == 0 {
		return nil
	}
	rawBin := strings.TrimSpace(cmd.Args[0])
	if rawBin == "" {
		return nil
	}
	baseBin := filepath.Base(rawBin)
	for _, pat := range grant.AllowedBinaries {
		p := strings.TrimSpace(pat)
		if p == "" {
			continue
		}
		if p == rawBin || p == baseBin || matchGlob(p, rawBin) || matchGlob(p, baseBin) {
			return nil
		}
	}
	return fmt.Errorf("binary %q is not permitted by grant allowed_binaries", baseBin)
}

func matchesAnyToolPattern(patterns []string, tool string) bool {
	for _, pat := range patterns {
		p := strings.TrimSpace(pat)
		if p == "" {
			continue
		}
		if p == tool || matchGlob(p, tool) {
			return true
		}
	}
	return false
}
