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
//go:embed lua/bordersquirrel.lua
var RexLuaModule string

// RexLuaCompatModule is the backwards-compatible flightdeck.lua shim that
// forwards require("flightdeck") to require("bordersquirrel").
//
//go:embed lua/flightdeck.lua
var RexLuaCompatModule string

// RexLuaModuleFileName is the canonical file name installed into the Rex config directory.
const RexLuaModuleFileName = "bordersquirrel.lua"

// RexLuaCompatFileName is the compatibility shim file name installed alongside
// RexLuaModuleFileName so existing require("flightdeck") configs keep working.
const RexLuaCompatFileName = "flightdeck.lua"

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

// InstallRexLuaModule atomically writes bordersquirrel.lua and the
// backwards-compatible flightdeck.lua shim into the Rex config directory so
// users can opt in with require("bordersquirrel") (or legacy require("flightdeck"))
// in init.lua. It never creates or modifies init.lua.
func InstallRexLuaModule(home, xdgConfigHome string) (string, error) {
	dir := RexConfigDir(home, xdgConfigHome)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create rex config dir %s: %w", dir, err)
	}
	dst := filepath.Join(dir, RexLuaModuleFileName)
	if err := writeAtomicRexLuaFile(dst, RexLuaModule); err != nil {
		return "", err
	}
	compatDst := filepath.Join(dir, RexLuaCompatFileName)
	if err := writeAtomicRexLuaFile(compatDst, RexLuaCompatModule); err != nil {
		return "", err
	}
	return dst, nil
}
