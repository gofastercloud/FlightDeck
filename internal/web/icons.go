package web

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"sync"
)

// PWA icon geometry and palette. The icons are drawn procedurally so that no
// binary blobs live in git; every calculation is integer-only so the encoded
// PNG bytes are identical across runs, platforms and compilers (no
// floating-point fused-multiply-add differences on arm64).
const (
	// IconSizeApple is the apple-touch-icon edge length in pixels.
	IconSizeApple = 180
	// IconSizeSmall is the minimum Android/Chromium manifest icon edge length.
	IconSizeSmall = 192
	// IconSizeLarge is the large manifest icon (also used as maskable).
	IconSizeLarge = 512

	// iconUnits is the resolution-independent coordinate space shapes are
	// described in (0..iconUnits on both axes).
	iconUnits = 1000
	// iconSupersample is the per-axis sample count used for anti-aliasing.
	iconSupersample = 4

	// The ring and arrow sit well inside the 80% maskable safe zone.
	iconCentre      = iconUnits / 2
	iconRingOuter   = 340
	iconRingInner   = 290
	iconArrowTipY   = 260
	iconArrowWingY  = 680
	iconArrowNotchY = 590
	iconArrowHalfW  = 160
)

// Palette; keep in step with --bg / --accent / --text in static/styles.css and
// the theme colours in static/manifest.webmanifest.
var (
	iconBackground = color.RGBA{R: 0x0b, G: 0x10, B: 0x16, A: 0xff}
	iconAccent     = color.RGBA{R: 0xf5, G: 0x9e, B: 0x0b, A: 0xff}
	iconArrow      = color.RGBA{R: 0xe6, G: 0xed, B: 0xf3, A: 0xff}
)

var (
	iconOnce  sync.Once
	iconCache map[string][]byte
)

// iconAssets returns the generated icon files keyed by their URL path. The map
// is built once and must be treated as read-only.
func iconAssets() map[string][]byte {
	iconOnce.Do(func() {
		apple := renderIcon(IconSizeApple)
		iconCache = map[string][]byte{
			"/icons/icon-180.png":   apple,
			"/icons/icon-192.png":   renderIcon(IconSizeSmall),
			"/icons/icon-512.png":   renderIcon(IconSizeLarge),
			"/apple-touch-icon.png": apple,
		}
	})
	return iconCache
}

// renderIcon draws the BorderSquirrel mark (amber border ring around a
// navigation chevron on the dark background) at size x size pixels and returns
// the PNG bytes.
func renderIcon(size int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	span := size * iconSupersample
	samples := uint32(iconSupersample * iconSupersample)
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			var r, g, b uint32
			for sy := 0; sy < iconSupersample; sy++ {
				v := (2*(y*iconSupersample+sy) + 1) * iconUnits / (2 * span)
				for sx := 0; sx < iconSupersample; sx++ {
					u := (2*(x*iconSupersample+sx) + 1) * iconUnits / (2 * span)
					c := iconColourAt(u, v)
					r += uint32(c.R)
					g += uint32(c.G)
					b += uint32(c.B)
				}
			}
			img.SetRGBA(x, y, color.RGBA{R: uint8(r / samples), G: uint8(g / samples), B: uint8(b / samples), A: 0xff})
		}
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&buf, img); err != nil {
		// Encoding an in-memory RGBA image cannot fail; surface loudly if it does.
		panic("web: encode icon: " + err.Error())
	}
	return buf.Bytes()
}

// iconColourAt returns the colour at (u, v) in icon units.
func iconColourAt(u, v int) color.RGBA {
	// Arrowhead: two triangles sharing the centre line, notched at the base.
	if inTriangle(u, v, iconCentre, iconArrowTipY, iconCentre+iconArrowHalfW, iconArrowWingY, iconCentre, iconArrowNotchY) ||
		inTriangle(u, v, iconCentre, iconArrowTipY, iconCentre-iconArrowHalfW, iconArrowWingY, iconCentre, iconArrowNotchY) {
		return iconArrow
	}
	dx, dy := u-iconCentre, v-iconCentre
	d2 := dx*dx + dy*dy
	if d2 <= iconRingOuter*iconRingOuter && d2 >= iconRingInner*iconRingInner {
		return iconAccent
	}
	return iconBackground
}

// inTriangle reports whether (px, py) lies inside (or on) the triangle abc
// using integer edge functions.
func inTriangle(px, py, ax, ay, bx, by, cx, cy int) bool {
	d1 := edge(px, py, ax, ay, bx, by)
	d2 := edge(px, py, bx, by, cx, cy)
	d3 := edge(px, py, cx, cy, ax, ay)
	hasNeg := d1 < 0 || d2 < 0 || d3 < 0
	hasPos := d1 > 0 || d2 > 0 || d3 > 0
	return !(hasNeg && hasPos)
}

func edge(px, py, ax, ay, bx, by int) int {
	return (px-bx)*(ay-by) - (ax-bx)*(py-by)
}
