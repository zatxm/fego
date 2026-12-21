//go:build linux && !android && (amd64 || arm64)

package platform

import "image"

func waylandPixels(logical int, scale uint32) int {
	return int((int64(logical)*int64(scale) + 60) / 120)
}

func (w *waylandWindow) surfaceEvent(proxy uintptr, op uint32, a *uintptr) {
	switch op {
	case wlFrameDone:
		wl.destroy(proxy)
		w.frame = 0
		return
	case wlSurfaceEvEnter:
		w.entered[*a] = true
	case wlSurfaceEvLeave:
		delete(w.entered, *a)
	case wlSurfaceEvPreferredBufferScale:
		w.bufferScale = uint32(max(1, min(8, int32(*a))))
	default:
		return
	}
	w.needsConfigure = w.configured
}

func (w *waylandWindow) configureSize() {
	scale := w.fractionalScale
	if w.viewport == 0 || scale == 0 {
		scale = w.bufferScale
		if scale == 0 {
			for output := range w.entered {
				scale = max(scale, w.b.outputs[output])
			}
		}
		scale = min(8, max(1, scale)) * 120
	}
	l, t, b := w.insets()
	logical := w.wanted.Add(image.Pt(2*l, t+b))
	if w.suggested.X > 0 {
		logical.X = w.suggested.X
	}
	if w.suggested.Y > 0 {
		logical.Y = w.suggested.Y
	}
	logical.X = max(2*l+1, logical.X)
	logical.Y = max(t+b+1, logical.Y)
	pixels := image.Pt(waylandPixels(logical.X, scale), waylandPixels(logical.Y, scale))
	if pixels.X > 16384 || pixels.Y > 16384 || int64(pixels.X)*int64(pixels.Y) > 64<<20 {
		w.b.err = errWaylandSize
		w.b.Quit()
		return
	}
	offset := image.Pt(waylandPixels(l, scale), waylandPixels(t, scale))
	changed := w.pixels != pixels || w.scale != scale || w.offset != offset || w.logical != logical || !w.shownFrame
	if !changed {
		return
	}
	w.stopFrame()
	w.releaseBuffers()
	w.scale, w.pixels, w.offset, w.logical = scale, pixels, offset, logical
	w.shownFrame, w.released = false, false
	if w.GPUActive() {
		ctx := w.graphics.renderer.ctx.(*eglContext)
		wlEGL.resize(ctx.native, int32(pixels.X), int32(pixels.Y), 0, 0)
	}
	w.decorDirty = decorFull
	wlRequest(w.shell, xdgSurfaceSetWindowGeometry, 0, 0, uintptr(logical.X), uintptr(logical.Y))
	opaque := wlNew(w.b.compositor, wlCompositorCreateRegion, "wl_region", 0)
	if opaque != 0 {
		wlRequest(opaque, wlRegionAdd, 0, 0, uintptr(logical.X), uintptr(logical.Y))
		if radius := w.cornerRadius(); radius != 0 {
			wlRequest(opaque, wlRegionSubtract, 0, 0, uintptr(radius), uintptr(radius))
			wlRequest(opaque, wlRegionSubtract, uintptr(logical.X-radius), 0, uintptr(radius), uintptr(radius))
		}
		wlRequest(w.surface, wlSurfaceSetOpaqueRegion, opaque)
		wlDrop(opaque, wlRegionDestroy)
	}
	w.setMinimum()
	if w.viewport != 0 {
		wlRequest(w.surface, wlSurfaceSetBufferScale, 1)
		wlRequest(w.viewport, wpViewportSetDestination, uintptr(logical.X), uintptr(logical.Y))
	} else {
		wlRequest(w.surface, wlSurfaceSetBufferScale, uintptr(scale/120))
	}
	w.AwaitGPU()
	content := w.contentPixels()
	w.emit(Event{Kind: Resize, Width: content.Dx(), Height: content.Dy(), Scale: float32(scale) / 120})
	if w.b.ime.window == w {
		w.b.ime.sent.active = false
	}
}

func (w *waylandWindow) contentPixels() image.Rectangle {
	l, _, b := w.insets()
	return image.Rectangle{Max: image.Pt(max(1, w.pixels.X-w.offset.X-waylandPixels(l, w.scale)), max(1, w.pixels.Y-w.offset.Y-waylandPixels(b, w.scale)))}
}
