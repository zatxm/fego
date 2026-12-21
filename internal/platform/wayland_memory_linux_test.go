//go:build linux && !android && (amd64 || arm64)

package platform

import (
	"bytes"
	"image"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ebitengine/purego"
)

func TestWaylandGPUDecorReuseAndIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &waylandBackend{}
		w := &waylandWindow{b: b, configured: true, shownFrame: true, logical: image.Pt(800, 600),
			pixels: image.Pt(800, 600), offset: image.Pt(wlResizeBorder, wlTitleHeight+wlResizeBorder), scale: 120, decorDirty: decorFull}
		b.windows = map[*waylandWindow]struct{}{w: {}}
		var first *byte
		upload := func(img *image.RGBA) {
			if first == nil {
				first = &img.Pix[0]
			} else if first != &img.Pix[0] {
				t.Fatal("allocated another buffer for decoration damage")
			}
		}
		w.uploadDecor(upload)
		if first == nil || b.timeout() != 250 {
			t.Fatal("missing initial decoration upload or idle deadline")
		}
		time.Sleep(200 * time.Millisecond)
		w.decorMotion(780, 20)
		w.uploadDecor(upload)
		time.Sleep(100 * time.Millisecond)
		w.service()
		if w.gpuDecor.Pix == nil || b.timeout() != 150 {
			t.Fatal("hover did not extend the idle deadline")
		}
		w.decorButton(780, 20, 1, true, 0, 0)
		w.uploadDecor(upload)
		if b.timeout() != 250 {
			t.Fatal("press did not extend the idle deadline")
		}
		time.Sleep(250 * time.Millisecond)
		if b.timeout() != 0 {
			t.Fatal("expired decoration buffer did not wake the backend")
		}
		w.service()
		if w.gpuDecor.Pix != nil || !w.gpuDecorIdleAt.IsZero() || b.timeout() != -1 {
			t.Fatal("idle buffer or deadline survived service")
		}
	})
}

func TestWaylandGPUDecorRelease(t *testing.T) {
	w := waylandWindow{logical: image.Pt(800, 600), pixels: image.Pt(800, 600),
		offset: image.Pt(wlResizeBorder, wlTitleHeight+wlResizeBorder), scale: 120}
	for _, release := range []func(*waylandWindow){(*waylandWindow).closeGPU, (*waylandWindow).destroySurface} {
		w.gpuDecor.Pix = make([]byte, 0, 256<<10)
		w.decorDirty = decorHeader
		w.uploadDecor(func(*image.RGBA) {})
		if cap(w.gpuDecor.Pix) != 256<<10 || w.gpuDecorIdleAt.IsZero() {
			t.Fatal("buffer at the size limit should be reusable")
		}
		release(&w)
		if w.gpuDecor.Pix != nil || !w.gpuDecorIdleAt.IsZero() {
			t.Fatal("teardown retained decoration pixels or deadline")
		}
	}
	w.logical.X, w.pixels.X = 2048, 2048
	w.decorDirty = decorFull
	var largest int
	w.uploadDecor(func(img *image.RGBA) { largest = max(largest, len(img.Pix)) })
	if largest <= 256<<10 || w.gpuDecor.Pix != nil || !w.gpuDecorIdleAt.IsZero() {
		t.Fatal("oversized buffer survived the last small decoration band")
	}
}

func TestWaylandLastWindowReleasesDecorFont(t *testing.T) {
	b := &waylandBackend{windows: make(map[*waylandWindow]struct{})}
	defer b.closeDecorFont()
	open := func() (*waylandWindow, *image.RGBA) {
		w := &waylandWindow{b: b, logical: image.Pt(400, 300), pixels: image.Pt(400, 300), scale: 120,
			offset: image.Pt(0, wlTitleHeight), maximized: true, title: "Test"}
		b.windows[w] = struct{}{}
		header := image.NewRGBA(image.Rect(0, 0, 400, wlTitleHeight))
		w.paintDecorPixels(header)
		return w, header
	}
	first, header := open()
	font := b.decorFont
	second, _ := open()
	first.Close()
	if font == nil || b.decorFont != font {
		t.Fatal("closing one of two windows discarded the shared font")
	}
	if width, _ := font.Measure(first.title, 13, false); width <= 0 {
		t.Fatal("font closed while still in use")
	}
	second.Close()
	if width, _ := font.Measure(first.title, 13, false); width != 0 || b.decorFont != nil {
		t.Fatal("last window did not close and clear the font")
	}
	reopened, next := open()
	defer reopened.Close()
	if b.decorFont == nil || b.decorFont == font || !bytes.Equal(header.Pix, next.Pix) {
		t.Fatal("reopening did not render the same title with a new font system")
	}
}

func TestWaylandCursorReleasesInactiveScale(t *testing.T) {
	load, cursor := loadWaylandCursor, wlCursor
	marshal, version := wl.marshal, wl.version
	defer func() {
		loadWaylandCursor, wlCursor = load, cursor
		wl.marshal, wl.version = marshal, version
	}()
	t.Setenv("XCURSOR_SIZE", "24")
	var loads, destroyed []uintptr
	loadWaylandCursor = func() bool { return true }
	wlCursor.load = func(_ string, size int32, _ uintptr) uintptr {
		loads = append(loads, uintptr(size))
		return uintptr(len(loads))
	}
	wlCursor.destroy = func(theme uintptr) { destroyed = append(destroyed, theme) }
	img := &wlCursorImage{w: 48, h: 48}
	wlCursor.get = func(uintptr, string) *wlCursorImages { return &wlCursorImages{count: 1, first: &img} }
	wlCursor.buffer = func(*wlCursorImage) uintptr { return 5 }
	wl.marshal = purego.NewCallback(func() uintptr { return 4 })
	wl.version = func(uintptr) uint32 { return 1 }

	i := waylandInput{b: &waylandBackend{}, pointer: 1, enterSerial: 2}
	w := &waylandWindow{scale: 120}
	i.setCursor(w, "text")
	i.setCursor(w, "pointer")
	w.scale = 150
	i.setCursor(w, "pointer")
	w.scale = 240
	i.setCursor(w, "text")
	w.scale = 120
	i.setCursor(w, "text")
	if !slices.Equal(loads, []uintptr{24, 48, 24}) || !slices.Equal(destroyed, []uintptr{1, 2}) || i.cursor.theme != 3 {
		t.Fatalf("loads=%v destroyed=%v current=%v", loads, destroyed, i.cursor.theme)
	}
	i.cursor.close()
	i.cursor.close()
	if !slices.Equal(destroyed, []uintptr{1, 2, 3}) || i.cursor != (waylandCursor{}) {
		t.Fatalf("after close: destroyed=%v cursor=%+v", destroyed, i.cursor)
	}
}

func TestWaylandStaleRectsCleanup(t *testing.T) {
	// Alternating one-pixel columns leave more than 64 disjoint copy spans.
	rect := image.Rect(0, 0, 141, 1)
	front := &waylandBuffer{img: *image.NewRGBA(rect), busy: true}
	back := &waylandBuffer{img: *image.NewRGBA(rect)}
	w := waylandWindow{configured: true, pixels: rect.Size(), front: front, buffers: [2]*waylandBuffer{front, back}}
	var damage []image.Rectangle
	for x := range rect.Dx() {
		front.img.Pix[4*x] = 1
		if x%2 != 0 {
			damage = append(damage, image.Rect(x, 0, x+1, 1))
		}
	}
	if w.beginBufferSkip(damage) != back {
		t.Fatal("missing back buffer")
	}
	for x := range rect.Dx() {
		if back.img.Pix[4*x] != byte(1-x%2) {
			t.Fatalf("incorrect retained pixel at %d", x)
		}
	}
	if w.staleA != nil || w.staleB != nil {
		t.Fatalf("retained oversized scratch: %d, %d", cap(w.staleA), cap(w.staleB))
	}
	if got := reuseStaleRects(make([]image.Rectangle, 64)); len(got) != 0 || cap(got) != 64 {
		t.Fatal("small scratch should be reusable")
	}
	for _, release := range []func(*waylandWindow){(*waylandWindow).releaseBuffers, (*waylandWindow).destroySurface} {
		window := waylandWindow{staleA: damage[:0], staleB: make([]image.Rectangle, 0, 4)}
		release(&window)
		if window.staleA != nil || window.staleB != nil {
			t.Fatal("released window retained stale rects")
		}
	}
}
