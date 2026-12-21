//go:build linux && !android && (amd64 || arm64)

package platform

import (
	"errors"
	"fmt"
	"image"
	"image/draw"
	"time"

	"golang.org/x/sys/unix"
)

var errWaylandSize = errors.New("Wayland window exceeds pixel budget")

// A background window that stopped updating gives its frame back; the full
// window costs 4 bytes per pixel, about 15 MiB at 2560×1536. The compositor
// keeps showing its own copy, and the next frame repaints all content.
const waylandIdleRelease = 10 * time.Second
const waylandSpareRelease = 500 * time.Millisecond

// idleDeadline is when an inactive window may release its frame, or zero.
func (w *waylandWindow) idleDeadline() time.Time {
	if !w.direct || w.activated || w.front == nil || w.painting != nil || w.frame != 0 || w.closed || w.hidden || w.suspended || w.GPUActive() {
		return time.Time{}
	}
	for _, b := range w.buffers {
		if b != nil && b.busy {
			return time.Time{}
		}
	}
	return w.lastCommit.Add(waylandIdleRelease)
}

func (w *waylandWindow) spareDeadline() time.Time {
	if w.closed || w.painting != nil || w.front == nil || w.GPUActive() {
		return time.Time{}
	}
	for _, b := range w.buffers {
		if b != nil && b != w.front && !b.busy {
			return w.lastCommit.Add(waylandSpareRelease)
		}
	}
	return time.Time{}
}

func (w *waylandWindow) releaseSpare() {
	for i, b := range w.buffers {
		if b != nil && b != w.front && !b.busy {
			b.close()
			w.buffers[i] = nil
		}
	}
}

func (w *waylandWindow) releaseIdle() {
	w.releaseBuffers()
	// Content and decorations are repainted into the next buffer. Without a
	// shown frame, an activation configure resizes, repainting everything.
	w.shownFrame, w.released = false, true
}

type waylandBuffer struct {
	id           uintptr
	img, content image.RGBA
	busy, valid  bool
	stale        wlDamage
}

type wlDamage struct {
	rects [16]image.Rectangle
	count int
}

func (d *wlDamage) add(r image.Rectangle) {
	if r.Empty() {
		return
	}
	if d.count == len(d.rects) {
		for _, p := range d.rects {
			r = r.Union(p)
		}
		d.count = 0
	}
	d.rects[d.count] = r
	d.count++
}

func (w *waylandWindow) newBuffer(size image.Point, isRGBA bool) (*waylandBuffer, error) {
	bytes := 4 * size.X * size.Y
	fd, err := unix.MemfdCreate("fego-wayland", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	if err = unix.Ftruncate(fd, int64(bytes)); err != nil {
		return nil, err
	}
	// The compositor retains its own fd and mapping.
	mem, err := unix.Mmap(fd, 0, bytes, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		return nil, err
	}
	pool := wlNew(w.b.shm, wlShmCreatePool, "wl_shm_pool", 0, uintptr(fd), uintptr(bytes))
	if pool == 0 {
		unix.Munmap(mem)
		return nil, errors.New("create Wayland shm pool")
	}
	format := uintptr(wlShmFormatArgb8888)
	if isRGBA {
		format = wlShmFormatAbgr8888
	}
	id := wlNew(pool, wlShmPoolCreateBuffer, "wl_buffer", 0, 0, uintptr(size.X), uintptr(size.Y), uintptr(size.X*4), format)
	wlDrop(pool, wlShmPoolDestroy)
	if id == 0 {
		unix.Munmap(mem)
		return nil, errors.New("create Wayland shm buffer")
	}
	return &waylandBuffer{id: id, img: image.RGBA{Pix: mem, Stride: size.X * 4, Rect: image.Rectangle{Max: size}}}, nil
}

func (b *waylandBuffer) close() {
	wlDrop(b.id, wlBufferDestroy)
	unix.Munmap(b.img.Pix)
}

func (w *waylandWindow) stopFrame() {
	wlForget(w.frame)
	w.frame = 0
}

func (w *waylandWindow) releaseBuffers() {
	for i, buf := range w.buffers {
		if buf != nil {
			buf.close()
			w.buffers[i] = nil
		}
	}
	w.front, w.painting = nil, nil
	w.staleA, w.staleB = nil, nil
	w.changed.count = 0
}

func (w *waylandWindow) canPresent() bool {
	if w.closed || w.hidden || w.suspended || !w.configured || w.frame != 0 || w.pixels.X == 0 {
		return false
	}
	if w.GPUActive() {
		return true
	}
	for _, b := range w.buffers {
		if b == nil || !b.busy {
			return true
		}
	}
	return false
}

func (w *waylandWindow) PresentationReady() bool {
	ready := w.canPresent()
	w.waiting = w.waiting || !ready
	return ready
}

func (w *waylandWindow) beginBuffer() *waylandBuffer {
	return w.beginBufferSkip(nil)
}

func reuseStaleRects(rects []image.Rectangle) []image.Rectangle {
	if cap(rects) > 64 {
		return nil
	}
	return rects[:0]
}

func (w *waylandWindow) beginBufferSkip(skip []image.Rectangle) *waylandBuffer {
	if w.painting != nil {
		return w.painting
	}
	if !w.PresentationReady() {
		return nil
	}
	buf := w.front
	if buf == nil || buf.busy {
		buf = nil
		for _, b := range w.buffers {
			if b != nil && !b.busy {
				buf = b
				break
			}
		}
		if buf == nil {
			var err error
			buf, err = w.newBuffer(w.pixels, w.b.shmRGBA)
			if err != nil {
				w.b.err = fmt.Errorf("allocate Wayland frame: %w", err)
				w.b.Quit()
				return nil
			}
			for i := range w.buffers {
				if w.buffers[i] == nil {
					w.buffers[i] = buf
					break
				}
			}
			buf.content = image.RGBA{Pix: buf.img.Pix[buf.img.PixOffset(w.offset.X, w.offset.Y):], Stride: buf.img.Stride, Rect: w.contentPixels()}
			wlListen(buf.id, func(_ uintptr, op uint32, _ *uintptr) {
				if op == wlBufferEvRelease {
					buf.busy = false
				}
			})
		}
		if w.front != nil {
			cur := w.staleA[:0]
			if !buf.valid {
				cur = append(cur, buf.img.Rect)
			} else {
				cur = append(cur, buf.stale.rects[:buf.stale.count]...)
			}
			next := w.staleB[:0]
			for _, d := range skip {
				sd := d.Add(w.offset)
				next = next[:0]
				for _, r := range cur {
					next = subtractRect(next, r, sd)
				}
				cur, next = next, cur[:0]
			}
			for _, r := range cur {
				draw.Draw(&buf.img, r, &w.front.img, r.Min, draw.Src)
			}
			w.staleA, w.staleB = reuseStaleRects(cur), reuseStaleRects(next)
		}
	}
	buf.stale.count = 0
	w.changed.count = 0
	w.painting = buf
	return buf
}

func (w *waylandWindow) commitBuffer() {
	buf := w.painting
	if buf == nil {
		return
	}
	w.painting = nil
	if w.decorDirty != decorClean {
		w.paintDecor(&buf.img)
		w.decorDirty = decorClean
	}
	if w.front == nil {
		w.changed.add(buf.img.Rect)
	}
	if w.changed.count == 0 {
		return
	}
	buf.busy, buf.valid = true, true
	w.front = buf
	w.shownFrame = true
	for _, other := range w.buffers {
		if other != nil && other != buf && other.valid {
			for _, r := range w.changed.rects[:w.changed.count] {
				other.stale.add(r)
			}
		}
	}
	w.lastCommit = time.Now()
	w.surfaceRequest(wlSurfaceAttach, buf.id, 0, 0)
	for _, r := range w.changed.rects[:w.changed.count] {
		w.surfaceRequest(wlSurfaceDamageBuffer, uintptr(r.Min.X), uintptr(r.Min.Y), uintptr(r.Dx()), uintptr(r.Dy()))
	}
	w.scheduleFrame()
	w.surfaceRequest(wlSurfaceCommit)
}

func (w *waylandWindow) surfaceRequest(op uint32, args ...uintptr) {
	copy(w.surfaceArgs[:], args)
	wlMarshal(w.surface, op, nil, w.surfaceVersion, 0, w.surfaceArgs[:len(args)]...)
}

func (w *waylandWindow) scheduleFrame() {
	w.surfaceArgs[0] = 0
	w.frame = wlMarshal(w.surface, wlSurfaceFrame, wl.interfaces["wl_callback"], w.surfaceVersion, 0, w.surfaceArgs[:1]...)
	if w.frame != 0 {
		// The temporary callback routes through the surface's existing handler.
		wl.addDispatcher(w.frame, wl.callback, w.surface, 0)
	}
}

func (w *waylandWindow) PresentDirect(damage []image.Rectangle, paint func(*image.RGBA, image.Rectangle)) bool {
	if w.front == nil {
		// A new or released frame has no pixels to keep.
		buf := w.beginBuffer()
		if buf == nil {
			return false
		}
		w.direct = true
		damage = []image.Rectangle{buf.content.Rect}
		w.decorDirty, w.released = decorFull, false
		for _, r := range damage {
			r = r.Intersect(buf.content.Rect)
			if r.Empty() {
				continue
			}
			paint(&buf.content, r)
			w.finishContent(&buf.content, r)
		}
		w.commitBuffer()
		return true
	}
	buf := w.beginBufferSkip(damage)
	if buf == nil {
		return false
	}
	w.direct = true
	for _, r := range damage {
		r = r.Intersect(buf.content.Rect)
		if r.Empty() {
			continue
		}
		paint(&buf.content, r)
		w.finishContent(&buf.content, r)
	}
	w.commitBuffer()
	return true
}

func (w *waylandWindow) finishContent(img *image.RGBA, r image.Rectangle) {
	if !w.b.shmRGBA {
		// wl_shm always supports ARGB. Convert only newly painted pixels when
		// the compositor does not advertise the Go RGBA byte layout.
		for y := r.Min.Y; y < r.Max.Y; y++ {
			row := img.Pix[img.PixOffset(r.Min.X, y):img.PixOffset(r.Max.X, y)]
			xCopyBGRX(row, row)
		}
	}
	w.changed.add(r.Add(w.offset))
}

func (w *waylandWindow) Present(img *image.RGBA, damage []image.Rectangle) {
	if img == nil {
		return
	}
	if w.GPUActive() {
		w.PresentGPURegions(w.contentPixels().Size(), func(upload func(*image.RGBA)) {
			if !w.shownFrame {
				upload(img)
				return
			}
			for _, r := range damage {
				if r = r.Intersect(img.Rect); !r.Empty() {
					upload(img.SubImage(r).(*image.RGBA))
				}
			}
		})
		return
	}
	if w.front == nil {
		damage = []image.Rectangle{img.Rect}
	}
	w.PresentDirect(damage, func(dst *image.RGBA, r image.Rectangle) {
		r = r.Intersect(img.Rect)
		draw.Draw(dst, r, img, r.Min, draw.Src)
	})
}

func (w *waylandWindow) PresentRegion(img *image.RGBA) {
	w.PresentRegions(func(upload func(*image.RGBA)) { upload(img) })
}

func (w *waylandWindow) PresentRegions(paint func(func(*image.RGBA))) {
	buf := w.beginBuffer()
	if buf == nil {
		return
	}
	paint(func(img *image.RGBA) {
		r := img.Rect.Intersect(buf.content.Rect)
		if r.Empty() {
			return
		}
		draw.Draw(&buf.content, r, img, r.Min, draw.Src)
		w.finishContent(&buf.content, r)
	})
	w.commitBuffer()
}

func (w *waylandWindow) ScrollPixels(r image.Rectangle, delta image.Point) bool {
	if w.GPUActive() {
		return w.graphics.scroll(r.Add(w.offset), delta)
	}
	if delta.X != 0 || delta.Y == 0 || w.front == nil || !r.In(w.front.content.Rect) {
		return false
	}
	dst := r.Intersect(r.Add(delta))
	if dst.Empty() {
		return false
	}
	buf := w.beginBufferSkip([]image.Rectangle{dst})
	if buf == nil {
		return false
	}
	if buf == w.front {
		moveWaylandPixels(&buf.content, dst, delta.Y)
	} else {
		src := dst.Sub(delta)
		draw.Draw(&buf.content, dst, &w.front.content, src.Min, draw.Src)
	}
	w.changed.add(dst.Add(w.offset))
	return true
}

func moveWaylandPixels(img *image.RGBA, dst image.Rectangle, dy int) {
	y, end, step := dst.Min.Y, dst.Max.Y, 1
	if dy > 0 {
		y, end, step = end-1, y-1, -1
	}
	n := 4 * dst.Dx()
	for ; y != end; y += step {
		at, from := img.PixOffset(dst.Min.X, y), img.PixOffset(dst.Min.X, y-dy)
		copy(img.Pix[at:at+n], img.Pix[from:from+n])
	}
}
