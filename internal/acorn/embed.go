package acorn

import (
	"embed"
	"io/fs"
)

//go:embed all:cartridges
var embeddedCartridges embed.FS

// DefaultBuiltinFS returns the embedded built-in cartridges filesystem.
func DefaultBuiltinFS() fs.FS {
	sub, err := fs.Sub(embeddedCartridges, "cartridges")
	if err != nil {
		panic("acorn: embedded cartridges sub-FS unavailable: " + err.Error())
	}
	return sub
}
