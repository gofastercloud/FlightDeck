package flightdeck

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// RexLuaModule is the optional native Rex Lua module embedded in the binary.
//
//go:embed lua/flightdeck.lua
var RexLuaModule string

// RexLuaModuleFileName is the file name installed into the Rex config directory.
const RexLuaModuleFileName = "flightdeck.lua"

// RexConfigDir returns the Rex configuration directory (<xdgConfigHome>/rex
// when xdgConfigHome is non-empty, otherwise <home>/.config/rex).
func RexConfigDir(home, xdgConfigHome string) string {
	if trimmed := strings.TrimSpace(xdgConfigHome); trimmed != "" {
		return filepath.Join(trimmed, "rex")
	}
	return filepath.Join(home, ".config", "rex")
}

// InstallRexLuaModule atomically writes flightdeck.lua into the Rex config
// directory so users can opt in with require("flightdeck") in init.lua.
// It never creates or modifies init.lua.
func InstallRexLuaModule(home, xdgConfigHome string) (string, error) {
	dir := RexConfigDir(home, xdgConfigHome)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create rex config dir %s: %w", dir, err)
	}
	dst := filepath.Join(dir, RexLuaModuleFileName)
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, []byte(RexLuaModule), 0o644); err != nil {
		return "", fmt.Errorf("write temp rex lua module %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("install rex lua module %s: %w", dst, err)
	}
	return dst, nil
}
