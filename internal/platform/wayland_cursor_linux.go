//go:build linux && !android && (amd64 || arm64)

package platform

import (
	"os"
	"strconv"
	"sync"

	"github.com/ebitengine/purego"
)

var wlCursor struct {
	load    func(string, int32, uintptr) uintptr
	destroy func(uintptr)
	get     func(uintptr, string) *wlCursorImages
	buffer  func(*wlCursorImage) uintptr
}

type wlCursorImages struct {
	count uint32
	first **wlCursorImage
}
type wlCursorImage struct{ w, h, x, y, delay uint32 }

var loadWaylandCursor = sync.OnceValue(func() bool {
	h, err := purego.Dlopen("libwayland-cursor.so.0", purego.RTLD_LOCAL|purego.RTLD_NOW)
	if err != nil {
		return false
	}
	for _, s := range []struct {
		name string
		f    any
	}{
		{"wl_cursor_theme_load", &wlCursor.load}, {"wl_cursor_theme_destroy", &wlCursor.destroy},
		{"wl_cursor_theme_get_cursor", &wlCursor.get}, {"wl_cursor_image_get_buffer", &wlCursor.buffer},
	} {
		p, e := purego.Dlsym(h, s.name)
		if e != nil {
			return false
		}
		purego.RegisterFunc(s.f, p)
	}
	return true
})

type waylandCursor struct {
	surface uintptr
	theme   uintptr
	last    string
	scale   uint32
}

func (w *waylandWindow) SetCursor(cursor string) {
	w.cursor = cursor
	i := &w.b.input
	if i.pointerWindow == w && w.decorHit(i.x, i.y) == decorContent {
		i.setCursor(w, cursor)
	}
}

func (i *waylandInput) setCursor(w *waylandWindow, name string) {
	if i.pointer == 0 || i.enterSerial == 0 {
		return
	}
	c := &i.cursor
	scale := min(8, max(1, (w.scale+119)/120))
	if c.last == name && c.scale == scale {
		return
	}
	// The seat has a single pointer surface. Only its current scale needs
	// an Xcursor theme and the associated shared-memory pool.
	if c.scale != scale {
		c.releaseTheme()
	}
	c.last, c.scale = name, scale
	shape, theme := waylandCursorShape(name)
	if i.shape != 0 {
		wlRequest(i.shape, wpCursorShapeDeviceV1SetShape, uintptr(i.enterSerial), shape)
		return
	}
	if !loadWaylandCursor() {
		return
	}
	if c.theme == 0 {
		size, err := strconv.Atoi(os.Getenv("XCURSOR_SIZE"))
		if err != nil || size < 1 || size > 128 {
			size = 24
		}
		c.theme = wlCursor.load(os.Getenv("XCURSOR_THEME"), int32(size)*int32(scale), i.b.shm)
	}
	if c.theme == 0 {
		return
	}
	icon := wlCursor.get(c.theme, theme)
	if icon == nil {
		icon = wlCursor.get(c.theme, "left_ptr")
	}
	if icon == nil || icon.count == 0 || icon.first == nil || *icon.first == nil {
		return
	}
	img := *icon.first
	buf := wlCursor.buffer(img)
	if buf == 0 {
		return
	}
	if c.surface == 0 {
		c.surface = wlNew(i.b.compositor, wlCompositorCreateSurface, "wl_surface", 0)
	}
	if c.surface == 0 {
		return
	}
	// Some themes return sizes other than the requested size. A wl_surface
	// without a viewport requires dimensions divisible by its buffer scale.
	for scale > 1 && (img.w%scale != 0 || img.h%scale != 0) {
		scale--
	}
	wlRequest(i.pointer, wlPointerSetCursor, uintptr(i.enterSerial), c.surface, uintptr(img.x/scale), uintptr(img.y/scale))
	wlRequest(c.surface, wlSurfaceSetBufferScale, uintptr(scale))
	wlRequest(c.surface, wlSurfaceAttach, buf, 0, 0)
	wlRequest(c.surface, wlSurfaceDamageBuffer, 0, 0, uintptr(img.w), uintptr(img.h))
	wlRequest(c.surface, wlSurfaceCommit)
}

func (c *waylandCursor) releaseTheme() {
	if c.theme != 0 {
		wlCursor.destroy(c.theme)
		c.theme = 0
	}
}

func (c *waylandCursor) close() {
	wlDrop(c.surface, wlSurfaceDestroy)
	c.releaseTheme()
	*c = waylandCursor{}
}

func waylandCursorShape(name string) (uintptr, string) {
	switch name {
	case "pointer":
		return wpCursorShapeDeviceV1ShapePointer, "hand2"
	case "text":
		return wpCursorShapeDeviceV1ShapeText, "xterm"
	case "crosshair":
		return wpCursorShapeDeviceV1ShapeCrosshair, "crosshair"
	case "move":
		return wpCursorShapeDeviceV1ShapeMove, "fleur"
	case "wait":
		return wpCursorShapeDeviceV1ShapeWait, "watch"
	case "ew-resize":
		return wpCursorShapeDeviceV1ShapeEwResize, "sb_h_double_arrow"
	case "ns-resize":
		return wpCursorShapeDeviceV1ShapeNsResize, "sb_v_double_arrow"
	case "nwse-resize":
		return wpCursorShapeDeviceV1ShapeNwseResize, "top_left_corner"
	case "nesw-resize":
		return wpCursorShapeDeviceV1ShapeNeswResize, "top_right_corner"
	default:
		return wpCursorShapeDeviceV1ShapeDefault, "left_ptr"
	}
}
