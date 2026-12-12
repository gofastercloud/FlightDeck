package bsq

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// RexLuaModule is the optional native Rex Lua module embedded in the binary.
//
//go:embed lua/bordersquirrel.lua
var RexLuaModule string

// RexLuaModuleFileName is the canonical file name installed into the Rex config directory.
const (
	RexLuaModuleFileName     = "bordersquirrel.lua"
	legacyRexLuaShimFileName = "flightdeck.lua"
)

// RexConfigDir returns the Rex configuration directory (<xdgConfigHome>/rex or <home>/.config/rex).
func RexConfigDir(home, xdgConfigHome string) string {
	if trimmed := strings.TrimSpace(xdgConfigHome); trimmed != "" {
		return filepath.Join(trimmed, "rex")
	}
	return filepath.Join(home, ".config", "rex")
}

// InstallRexLuaModule atomically writes bordersquirrel.lua into the Rex config directory
// and removes any stale legacy flightdeck.lua shim.
func InstallRexLuaModule(home, xdgConfigHome string) (string, error) {
	dir := RexConfigDir(home, xdgConfigHome)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create rex config dir %s: %w", dir, err)
	}
	dst := filepath.Join(dir, RexLuaModuleFileName)
	if err := WriteFileAtomic(dst, []byte(RexLuaModule), 0o644); err != nil {
		return "", err
	}
	legacyDst := filepath.Join(dir, legacyRexLuaShimFileName)
	if err := os.Remove(legacyDst); err != nil && !os.IsNotExist(err) {
		return "", fmt.Errorf("remove stale legacy rex lua shim %s: %w", legacyDst, err)
	}
	return dst, nil
}
