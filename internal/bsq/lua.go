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
const RexLuaModuleFileName = "bordersquirrel.lua"

const legacyRexLuaShimFileName = "flightdeck.lua"

// RexConfigDir returns the Rex configuration directory (<xdgConfigHome>/rex
// when xdgConfigHome is non-empty, otherwise <home>/.config/rex).
func RexConfigDir(home, xdgConfigHome string) string {
	if trimmed := strings.TrimSpace(xdgConfigHome); trimmed != "" {
		return filepath.Join(trimmed, "rex")
	}
	return filepath.Join(home, ".config", "rex")
}

func writeAtomicRexLuaFile(dst, content string) error {
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return fmt.Errorf("write temp rex lua module %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("install rex lua module %s: %w", dst, err)
	}
	return nil
}

// InstallRexLuaModule atomically writes bordersquirrel.lua into the Rex config
// directory and removes any stale legacy flightdeck.lua shim so users can
// opt in with require("bordersquirrel") in init.lua. It never creates or
// modifies init.lua.
func InstallRexLuaModule(home, xdgConfigHome string) (string, error) {
	dir := RexConfigDir(home, xdgConfigHome)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create rex config dir %s: %w", dir, err)
	}
	dst := filepath.Join(dir, RexLuaModuleFileName)
	if err := writeAtomicRexLuaFile(dst, RexLuaModule); err != nil {
		return "", err
	}
	legacyDst := filepath.Join(dir, legacyRexLuaShimFileName)
	if err := os.Remove(legacyDst); err != nil && !os.IsNotExist(err) {
		return "", fmt.Errorf("remove stale legacy rex lua shim %s: %w", legacyDst, err)
	}
	return dst, nil
}
