//go:build linux && !android && (amd64 || arm64)

package platform

import (
	"slices"
	"testing"
	"time"
)

func TestXRenderIdleSourceReallocation(t *testing.T) {
	createPixmap, freePixmap, picture, freePicture := xr.createPixmap, xr.freePixmap, xr.picture, xr.freePicture
	defer func() {
		xr.createPixmap, xr.freePixmap, xr.picture, xr.freePicture = createPixmap, freePixmap, picture, freePicture
	}()
	var freed []uintptr
	var pixmap uintptr
	xr.createPixmap = func(d, drawable uintptr, width, rows, depth uint32) uintptr {
		if d != 1 || drawable != 2 || width != 800 || rows != xUploadBytes/(800*4) || depth != 24 {
			t.Fatalf("unexpected pixmap args: %d %d %d %d %d", d, drawable, width, rows, depth)
		}
		pixmap += 10
		return pixmap
	}
	xr.picture = func(d, pix, format, _, _ uintptr) uintptr {
		if d != 1 || pix != pixmap || format != 3 {
			t.Fatalf("unexpected picture args: %d %d %d", d, pix, format)
		}
		return pix + 1
	}
	xr.freePicture = func(_, src uintptr) { freed = append(freed, src) }
	xr.freePixmap = func(_, pix uintptr) int32 {
		freed = append(freed, pix)
		return 1
	}
	now := time.Now()
	b := &xBackend{display: 1, depth: 24}
	w := &xWindow{b: b, id: 2, width: 800, height: 600, uploadIdleAt: now.Add(xUploadIdleTime)}
	b.windows = map[uintptr]*xWindow{w.id: w}
	w.render = xRenderPresenter{format: 3, dst: 4}
	w.render.resize(w, w.width)
	if wait := b.reclaimUploads(now); wait != xUploadIdleTime || len(freed) != 0 {
		t.Fatalf("premature release: wait=%v freed=%v", wait, freed)
	}
	if wait := b.reclaimUploads(w.uploadIdleAt); wait >= 0 || w.render != (xRenderPresenter{format: 3, dst: 4}) {
		t.Fatalf("idle release: wait=%v render=%+v", wait, w.render)
	}
	w.releaseUploads()
	if !slices.Equal(freed, []uintptr{11, 10}) {
		t.Fatalf("freed %v, want source picture and pixmap exactly once", freed)
	}
	w.render.resize(w, w.width)
	w.render.resize(w, w.width)
	if w.render.pix != 20 || w.render.src != 21 || w.render.rows == 0 || w.render.width != w.width {
		t.Fatalf("same-width source was not recreated and reused: %+v", w.render)
	}
	w.render.close(b.display)
	w.releaseUploads()
	if !slices.Equal(freed, []uintptr{11, 10, 21, 20, 4}) {
		t.Fatalf("unexpected frees after close: %v", freed)
	}
}
