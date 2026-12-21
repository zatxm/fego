//go:build linux && !android && (amd64 || arm64)

package platform

import (
	"errors"
	"fmt"
	"image"
	"sync"
	"time"

	"github.com/ebitengine/purego"
)

var wlEGL struct {
	create  func(uintptr, int32, int32) uintptr
	resize  func(uintptr, int32, int32, int32, int32)
	destroy func(uintptr)
}

var loadWaylandEGL = sync.OnceValue(func() error {
	if err := loadEGL(); err != nil {
		return err
	}
	lib, err := purego.Dlopen("libwayland-egl.so.1", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return err
	}
	for _, s := range []struct {
		name string
		fn   any
	}{
		{"wl_egl_window_create", &wlEGL.create}, {"wl_egl_window_resize", &wlEGL.resize}, {"wl_egl_window_destroy", &wlEGL.destroy},
	} {
		p, e := purego.Dlsym(lib, s.name)
		if e != nil {
			return e
		}
		purego.RegisterFunc(s.fn, p)
	}
	return nil
})

// Keep only the display across short suspend/resume or renderer changes.
// Contexts, textures, EGL surfaces and wl_egl_windows are destroyed immediately.
// Repeated eglInitialize/eglTerminate can grow the driver's native allocator.
func (b *waylandBackend) retireEGLContext() {
	b.eglWindows--
	if b.eglWindows == 0 {
		b.eglIdleAt = time.Now().Add(time.Second)
	}
}

func (b *waylandBackend) expireEGL(now time.Time) {
	if !b.eglIdleAt.IsZero() && !now.Before(b.eglIdleAt) {
		b.releaseEGL()
	}
}

func (b *waylandBackend) releaseEGL() {
	b.eglIdleAt = time.Time{}
	if b.eglWindows == 0 && b.eglDisplay != 0 {
		egl.terminate(b.eglDisplay)
		b.eglDisplay = 0
	}
}

func (w *waylandWindow) newGPUContext() (glContext, error) {
	if err := loadWaylandEGL(); err != nil {
		return nil, err
	}
	b := w.b
	if b.eglDisplay == 0 {
		d := egl.getDisplay(0x31d8, b.display, nil) // EGL_PLATFORM_WAYLAND_KHR
		var major, minor int32
		if d == 0 || egl.initialize(d, &major, &minor) == 0 {
			return nil, fmt.Errorf("initialize Wayland EGL: %#x", egl.getError())
		}
		b.eglDisplay = d
	}
	display := b.eglDisplay
	if egl.bindAPI(0x30a2) == 0 {
		return nil, errors.New("EGL OpenGL API unavailable")
	}
	config, err := chooseEGLWindowConfig(display, nil)
	if err != nil {
		return nil, err
	}
	if config == 0 {
		return nil, errors.New("no Wayland EGL window config")
	}
	contextAttributes := [...]int32{0x3098, 3, 0x30fb, 3, 0x30fd, 1, 0x3038}
	ctx := egl.createContext(display, config, 0, &contextAttributes[0])
	if ctx == 0 {
		return nil, fmt.Errorf("create Wayland OpenGL context: %#x", egl.getError())
	}
	native := wlEGL.create(w.surface, int32(w.pixels.X), int32(w.pixels.Y))
	if native == 0 {
		egl.destroyContext(display, ctx)
		return nil, errors.New("create wl_egl_window")
	}
	surface := egl.createSurface(display, config, native, nil)
	if surface == 0 {
		wlEGL.destroy(native)
		egl.destroyContext(display, ctx)
		return nil, fmt.Errorf("create Wayland EGL surface: %#x", egl.getError())
	}
	b.eglIdleAt = time.Time{}
	b.eglWindows++
	c := &eglContext{display: display, surface: surface, context: ctx, wayland: b, native: native}
	if err := c.initializePresent(); err != nil {
		return nil, err
	}
	return c, nil
}

func (w *waylandWindow) GPUActive() bool { return w.graphics.renderer != nil }

func (w *waylandWindow) SetGPUEnabled(enabled bool) bool {
	if w.closed || enabled == w.graphics.requested {
		return false
	}
	w.graphics.requested, w.gpuFailed = enabled, false
	if enabled {
		if !w.configured {
			go func() { _ = loadWaylandEGL() }()
			return false
		}
		return w.AwaitGPU()
	}
	was := w.GPUActive()
	w.closeGPU()
	if was {
		w.stopFrame()
		w.shownFrame = false
		w.decorDirty = decorFull
	}
	return was
}

func (w *waylandWindow) AwaitGPU() bool {
	if w.closed || w.hidden || w.suspended || !w.configured || w.pixels.X == 0 || !w.graphics.requested || w.gpuFailed || w.GPUActive() {
		return false
	}
	w.gpuFailed = !w.graphics.open(w.newGPUContext)
	if w.gpuFailed {
		w.b.releaseEGL()
		return false
	}
	if w.gpuShader != "" {
		_ = w.graphics.shader(w.gpuShader)
	}
	w.stopFrame()
	w.releaseBuffers()
	w.shownFrame = false
	w.decorDirty = decorFull
	return true
}

func (w *waylandWindow) closeGPU() {
	w.graphics.close()
	w.releaseGPUDecor()
	w.gpuUpload = image.RGBA{}
}

func (w *waylandWindow) releaseGPUDecor() {
	w.gpuDecor = image.RGBA{}
	w.gpuDecorIdleAt = time.Time{}
}

func (w *waylandWindow) SetFragmentShader(source string) error {
	if err := w.graphics.shader(source); err != nil {
		return err
	}
	w.gpuShader = source
	return nil
}

func (w *waylandWindow) uploadDecor(upload func(*image.RGBA)) {
	for _, r := range w.decorBands() {
		if r.Empty() {
			continue
		}
		n := r.Dx() * r.Dy() * 4
		if cap(w.gpuDecor.Pix) < n {
			w.gpuDecor.Pix = make([]byte, n)
		}
		w.gpuDecor.Pix = w.gpuDecor.Pix[:n]
		w.gpuDecor.Rect, w.gpuDecor.Stride = r, r.Dx()*4
		w.paintDecorPixels(&w.gpuDecor)
		upload(&w.gpuDecor)
	}
	w.decorDirty = decorClean
	// Reuse a typical title bar across hover and press events.
	if w.serverDecor || cap(w.gpuDecor.Pix) > 256<<10 {
		w.releaseGPUDecor()
	} else if w.gpuDecor.Pix != nil {
		w.gpuDecorIdleAt = time.Now().Add(250 * time.Millisecond)
	}
}

func (w *waylandWindow) PresentGPURegions(_ image.Point, paint func(func(*image.RGBA))) bool {
	if !w.GPUActive() {
		return false
	}
	w.scheduleFrame()
	ok := w.graphics.presentRegions(w.pixels, func(upload func(*image.RGBA)) {
		if w.decorDirty != decorClean {
			w.uploadDecor(upload)
		}
		paint(func(img *image.RGBA) {
			w.gpuUpload = *img
			w.gpuUpload.Rect = img.Rect.Add(w.offset)
			upload(&w.gpuUpload)
			w.gpuUpload = image.RGBA{}
		})
	})
	if ok {
		w.shownFrame = true
		return true
	}
	w.closeGPU()
	w.gpuFailed = true
	w.stopFrame()
	w.needsConfigure, w.shownFrame = true, false
	w.b.Wake()
	return false
}
