package web

import (
	"sync"
)

// PWA and macOS Dock icon dimensions in pixels.
const (
	// IconSizeFavicon is the browser tab / favicon edge length in pixels.
	IconSizeFavicon = 32
	// IconSizeApple is the apple-touch-icon edge length in pixels.
	IconSizeApple = 180
	// IconSizeSmall is the minimum Android/Chromium manifest icon edge length.
	IconSizeSmall = 192
	// IconSizeLarge is the large manifest icon (also used as maskable).
	IconSizeLarge = 512
)

var (
	iconOnce  sync.Once
	iconCache map[string][]byte
)

// iconAssets returns the embedded BorderSquirrel mascot PNGs keyed by their URL
// path. The map is built once from static/icons/*.png and must be treated as
// read-only.
func iconAssets() map[string][]byte {
	iconOnce.Do(func() {
		icon32 := mustReadStaticIcon("static/icons/icon-32.png")
		icon180 := mustReadStaticIcon("static/icons/icon-180.png")
		icon192 := mustReadStaticIcon("static/icons/icon-192.png")
		icon512 := mustReadStaticIcon("static/icons/icon-512.png")
		iconCache = map[string][]byte{
			"/icons/icon-32.png":    icon32,
			"/icons/icon-180.png":   icon180,
			"/icons/icon-192.png":   icon192,
			"/icons/icon-512.png":   icon512,
			"/apple-touch-icon.png": icon180,
			"/favicon.png":          icon32,
			"/favicon.ico":          icon32,
		}
	})
	return iconCache
}

func mustReadStaticIcon(path string) []byte {
	data, err := staticFS.ReadFile(path)
	if err != nil {
		// The embed directive guarantees static/icons/*.png exist; failure is a
		// build/packaging error rather than a runtime condition.
		panic("web: read embedded icon " + path + ": " + err.Error())
	}
	return data
}
