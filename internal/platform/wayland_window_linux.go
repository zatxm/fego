//go:build linux && !android && (amd64 || arm64)

package platform

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type waylandWindow struct {
	b                                                                   *waylandBackend
	emit                                                                func(Event)
	surface, shell, top, decoration, viewport, fractional, frame, token uintptr
	title, appID, cursor                                                string
	wanted, minimum, suggested, logical, pixels, offset                 image.Point
	entered                                                             map[uintptr]bool
	scale, fractionalScale, bufferScale                                 uint32
	hidden, closed, configured, needsConfigure, waiting                 bool
	maximized, activated, suspended, serverDecor, tiled                 bool
	surfaceVersion                                                      uint32
	surfaceArgs                                                         [4]uintptr
	textInput                                                           waylandTextState
	shownFrame                                                          bool
	graphics                                                            gpuState
	gpuFailed                                                           bool
	gpuShader                                                           string
	gpuDecor                                                            image.RGBA
	gpuDecorIdleAt                                                      time.Time
	gpuUpload                                                           image.RGBA
	accessMu                                                            sync.Mutex
	access                                                              *atspiBridge
	accessPtr                                                           atomic.Pointer[atspiBridge]
	accessReady                                                         chan struct{}
	accessTried                                                         bool
	decorDirty                                                          waylandDecorDamage
	decorHover, decorPressed                                            int
	decorColors                                                         [5]color.RGBA
	titleIcon                                                           *image.NRGBA
	titleIconRaster                                                     *image.RGBA
	lastTitleClick                                                      uint32
	lastTitleX, lastTitleY                                              float32
	buffers                                                             [2]*waylandBuffer
	front, painting                                                     *waylandBuffer
	changed                                                             wlDamage
	staleA, staleB                                                      []image.Rectangle
	direct                                                              bool      // the host repaints any region through PresentDirect
	released                                                            bool      // the idle frame was given back
	lastCommit                                                          time.Time // of the last CPU frame
}

func (b *waylandBackend) Open(o Options, emit func(Event)) (Window, error) {
	if o.Width < 1 || o.Height < 1 || o.Width > 16384 || o.Height > 16384 {
		return nil, errors.New("invalid Wayland window size")
	}
	w := &waylandWindow{b: b, emit: emit, wanted: image.Pt(o.Width, o.Height), minimum: o.Minimum, entered: make(map[uintptr]bool),
		title: wlClean(o.Title), appID: wlClean(o.AppID), titleIcon: o.TitleBarIcon, scale: 120, cursor: "default", decorDirty: decorFull}
	if err := w.createSurface(); err != nil {
		return nil, err
	}
	b.windows[w] = struct{}{}
	w.startAccessibility()
	return w, nil
}

func (w *waylandWindow) createSurface() error {
	b := w.b
	w.surface = wlNew(b.compositor, wlCompositorCreateSurface, "wl_surface", 0)
	if w.surface == 0 {
		return errors.New("create Wayland surface")
	}
	b.surfaces[w.surface] = w
	w.surfaceVersion = wl.version(w.surface)
	wlListen(w.surface, w.surfaceEvent)
	w.shell = wlNew(b.shell, xdgWmBaseGetXdgSurface, "xdg_surface", 0, w.surface)
	if w.shell != 0 {
		w.top = wlNew(w.shell, xdgSurfaceGetToplevel, "xdg_toplevel", 0)
	}
	if w.top == 0 {
		w.destroySurface()
		return errors.New("create Wayland toplevel")
	}
	wlListen(w.shell, w.configureEvent)
	wlListen(w.top, w.toplevelEvent)
	if b.viewporter != 0 && b.fractional != 0 {
		w.viewport = wlNew(b.viewporter, wpViewporterGetViewport, "wp_viewport", 0, w.surface)
		w.fractional = wlNew(b.fractional, wpFractionalScaleManagerV1GetFractionalScale, "wp_fractional_scale_v1", 0, w.surface)
		wlListen(w.fractional, func(_ uintptr, op uint32, a *uintptr) {
			if op == wpFractionalScaleV1EvPreferredScale && *a > 0 && *a <= 960 {
				w.fractionalScale = uint32(*a)
				w.needsConfigure = w.configured
			}
		})
	}
	if b.decoration != 0 {
		w.decoration = wlNew(b.decoration, zxdgDecorationManagerV1GetToplevelDecoration, "zxdg_toplevel_decoration_v1", 0, w.top)
		wlListen(w.decoration, func(_ uintptr, op uint32, a *uintptr) {
			if op == zxdgToplevelDecorationV1EvConfigure {
				server := *a == zxdgToplevelDecorationV1ModeServerSide
				w.needsConfigure = w.needsConfigure || (server != w.serverDecor && w.configured)
				w.serverDecor = server
			}
		})
	}
	w.mapSurface()
	return nil
}

func wlClean(s string) string { return strings.ReplaceAll(strings.ToValidUTF8(s, "�"), "\x00", "") }

func (w *waylandWindow) mapSurface() {
	wlRequestString(w.top, xdgToplevelSetTitle, w.title)
	if w.appID != "" {
		wlRequestString(w.top, xdgToplevelSetAppId, w.appID)
	}
	w.setMinimum()
	if w.decoration != 0 {
		mode := zxdgToplevelDecorationV1ModeServerSide
		if w.titleIcon != nil {
			mode = zxdgToplevelDecorationV1ModeClientSide
		}
		wlRequest(w.decoration, zxdgToplevelDecorationV1SetMode, uintptr(mode))
	}
	if w.maximized {
		wlRequest(w.top, xdgToplevelSetMaximized)
	}
	wlRequest(w.surface, wlSurfaceCommit)
}

func (w *waylandWindow) configureEvent(_ uintptr, op uint32, a *uintptr) {
	if op == xdgSurfaceEvConfigure {
		wlRequest(w.shell, xdgSurfaceAckConfigure, *a)
		if !w.hidden {
			w.configured, w.needsConfigure = true, true
		}
	}
}

func (w *waylandWindow) toplevelEvent(_ uintptr, op uint32, raw *uintptr) {
	switch op {
	case xdgToplevelEvClose:
		w.emit(Event{Kind: Close})
	case xdgToplevelEvConfigure:
		a := wlArgs(raw, 3)
		w.suggested = image.Pt(int(int32(a[0])), int(int32(a[1])))
		array := wlArrayValue(&a[2])
		maximized, activated, tiled, suspended := false, false, false, false
		if array != nil {
			for _, s := range wlStates(array) {
				switch s {
				case xdgToplevelStateMaximized:
					maximized = true
				case xdgToplevelStateActivated:
					activated = true
				case xdgToplevelStateTiledLeft, xdgToplevelStateTiledRight, xdgToplevelStateTiledTop, xdgToplevelStateTiledBottom:
					tiled = true
				case xdgToplevelStateSuspended:
					suspended = true
				}
			}
		}
		if maximized != w.maximized || activated != w.activated || tiled != w.tiled {
			w.decorDirty = decorFull
		}
		if suspended != w.suspended {
			w.suspended = suspended
			w.waiting = true
			if suspended {
				w.stopFrame()
				w.closeGPU()
				w.shownFrame = false
				w.releaseBuffers()
			}
		}
		w.maximized, w.activated, w.tiled = maximized, activated, tiled
	}
}

func (w *waylandWindow) service() {
	if w.closed || !w.configured || w.hidden || w.suspended {
		return
	}
	if w.needsConfigure {
		w.needsConfigure = false
		oldScale := w.scale
		w.configureSize()
		if i := &w.b.input; w.scale != oldScale && i.pointerWindow == w && i.shape == 0 {
			// A stationary pointer may change scale with its window.
			i.setCursor(w, i.cursor.last)
		}
	}
	if w.waiting && w.canPresent() {
		w.waiting = false
		w.emit(Event{Kind: PresentReady})
	}
	if w.decorDirty != decorClean && w.shownFrame && w.canPresent() {
		if w.GPUActive() {
			w.PresentGPURegions(w.contentPixels().Size(), func(func(*image.RGBA)) {})
		} else if w.beginBuffer() != nil {
			w.commitBuffer()
		}
	}
	if a := w.accessPtr.Load(); a != nil {
		a.drain(w.emit)
	}
	now := time.Now()
	if at := w.idleDeadline(); !at.IsZero() && !now.Before(at) {
		w.releaseIdle()
	} else if at := w.spareDeadline(); !at.IsZero() && !now.Before(at) {
		w.releaseSpare()
	}
	w.graphics.trimScratch(now)
	if at := w.gpuDecorIdleAt; !at.IsZero() && !now.Before(at) {
		w.releaseGPUDecor()
	}
	if w.released && w.decorDirty != decorClean && w.canPresent() {
		// Decorations changed while the frame was released: repaint it all.
		w.released = false
		w.emit(Event{Kind: Paint})
	}
}

func (w *waylandWindow) setMinimum() {
	l, t, b := w.insets()
	width, height := w.minimum.X, w.minimum.Y
	if width > 0 {
		width += 2 * l
	}
	if height > 0 {
		height += t + b
	}
	wlRequest(w.top, xdgToplevelSetMinSize, uintptr(width), uintptr(height))
}

func (w *waylandWindow) SetTitle(s string) {
	if w.closed {
		return
	}
	w.title = wlClean(s)
	if w.hidden {
		return
	}
	wlRequestString(w.top, xdgToplevelSetTitle, w.title)
	w.dirtyHeader()
}

func (w *waylandWindow) SetSize(width, height int) {
	if w.closed || width < 1 || height < 1 || width > 16384 || height > 16384 {
		return
	}
	w.wanted = image.Pt(max(width, w.minimum.X), max(height, w.minimum.Y))
	if !w.maximized && !w.tiled {
		w.suggested = image.Point{}
		w.needsConfigure = w.configured
	}
}

func (w *waylandWindow) SetMaximized(on bool) {
	if w.closed {
		return
	}
	if w.hidden {
		w.maximized = on
		return
	}
	if on {
		wlRequest(w.top, xdgToplevelSetMaximized)
	} else {
		wlRequest(w.top, xdgToplevelUnsetMaximized)
	}
}

func (w *waylandWindow) Maximized() bool { return w.maximized }

func (w *waylandWindow) Show() {
	if !w.closed && w.hidden {
		w.hidden = false
		if err := w.createSurface(); err != nil {
			w.b.err = err
			w.b.Quit()
		}
	}
}

func (w *waylandWindow) Hide() {
	if w.closed || w.hidden {
		return
	}
	w.hidden, w.configured, w.needsConfigure = true, false, false
	w.stopFrame()
	w.closeGPU()
	w.shownFrame = false
	wlRequest(w.surface, wlSurfaceAttach, 0, 0, 0)
	wlRequest(w.surface, wlSurfaceCommit)
	w.destroySurface()
}

func (w *waylandWindow) Activate() {
	if w.closed {
		return
	}
	w.Show()
	if w.b.activation == 0 || w.surface == 0 {
		return
	}
	if value := os.Getenv("XDG_ACTIVATION_TOKEN"); value != "" {
		_ = os.Unsetenv("XDG_ACTIVATION_TOKEN")
		w.activateToken(value)
		return
	}
	input := &w.b.input
	if w.token != 0 || input.serial == 0 || w.b.seat == 0 {
		return
	}
	w.token = wlNew(w.b.activation, xdgActivationV1GetActivationToken, "xdg_activation_token_v1", 0)
	wlListen(w.token, func(p uintptr, op uint32, a *uintptr) {
		if op == xdgActivationTokenV1EvDone {
			w.activateToken(wlString(a))
			wlDrop(p, xdgActivationTokenV1Destroy)
			w.token = 0
		}
	})
	wlRequest(w.token, xdgActivationTokenV1SetSerial, uintptr(input.serial), w.b.seat)
	if origin := input.keyboardWindow; origin != nil {
		wlRequest(w.token, xdgActivationTokenV1SetSurface, origin.surface)
	}
	if w.appID != "" {
		wlRequestString(w.token, xdgActivationTokenV1SetAppId, w.appID)
	}
	wlRequest(w.token, xdgActivationTokenV1Commit)
}

func (w *waylandWindow) activateToken(token string) {
	wlRequestStringObject(w.b.activation, xdgActivationV1Activate, token, w.surface)
}

func (w *waylandWindow) Close() {
	if w.closed {
		return
	}
	w.accessMu.Lock()
	w.closed = true
	access := w.access
	w.access = nil
	w.accessPtr.Store(nil)
	w.accessMu.Unlock()
	if _, registered := w.b.windows[w]; registered {
		delete(w.b.windows, w)
		if len(w.b.windows) == 0 {
			w.b.closeDecorFont()
		}
	}
	if access != nil {
		access.close()
	}
	w.destroySurface()
	w.titleIcon = nil
	w.entered = nil
	w.emit = nil
}

// Recreate the role when showing again. Some compositors do not send a fresh
// initial configure for an unmapped role even after another empty commit.
func (w *waylandWindow) destroySurface() {
	w.titleIconRaster = nil
	w.releaseBuffers()
	w.closeGPU()
	if w.surface == 0 {
		return
	}
	delete(w.b.surfaces, w.surface)
	w.b.input.removeWindow(w)
	w.b.ime.removeWindow(w)
	w.stopFrame()
	wlDrop(w.token, xdgActivationTokenV1Destroy)
	wlDrop(w.decoration, zxdgToplevelDecorationV1Destroy)
	wlDrop(w.fractional, wpFractionalScaleV1Destroy)
	wlDrop(w.viewport, wpViewportDestroy)
	wlDrop(w.top, xdgToplevelDestroy)
	wlDrop(w.shell, xdgSurfaceDestroy)
	wlDrop(w.surface, wlSurfaceDestroy)
	w.surface, w.shell, w.top, w.decoration, w.viewport, w.fractional, w.token = 0, 0, 0, 0, 0, 0, 0
	w.configured, w.needsConfigure, w.suspended, w.shownFrame, w.released = false, false, false, false, false
	w.activated, w.serverDecor, w.tiled = false, false, false
	w.fractionalScale, w.bufferScale = 0, 0
	w.suggested = image.Point{}
	clear(w.entered)
}

func (w *waylandWindow) startAccessibility() {
	w.accessMu.Lock()
	if w.accessTried {
		w.accessMu.Unlock()
		return
	}
	w.accessTried = true
	ready := make(chan struct{})
	w.accessReady = ready
	title, bounds := w.title, w.contentPixels()
	w.accessMu.Unlock()
	go func() {
		defer close(ready)
		address := atspiAddress()
		if address == "" {
			return
		}
		w.accessMu.Lock()
		closed := w.closed
		w.accessMu.Unlock()
		if closed {
			return
		}
		a, err := newATSPIWithCoordinates(address, title, bounds, w.b.Wake, true)
		if err != nil {
			fmt.Fprintln(os.Stderr, "fego accessibility:", err)
			return
		}
		w.accessMu.Lock()
		closed = w.closed
		if !closed {
			w.access = a
			w.accessPtr.Store(a)
		}
		w.accessMu.Unlock()
		if closed {
			a.close()
			return
		}
		if a.active() {
			w.b.Wake()
		}
	}()
}

func (w *waylandWindow) AccessibilityActive() bool {
	if a := w.accessPtr.Load(); a != nil {
		return a.active()
	}
	return false
}

func (w *waylandWindow) SetAccessibility(nodes []AccessNode) {
	if w.closed || !w.configured {
		return
	}
	bounds := w.contentPixels()
	if !w.accessTried {
		w.accessTried = true
		if address := atspiAddress(); address != "" {
			var err error
			w.access, err = newATSPIWithCoordinates(address, w.title, bounds, w.b.Wake, true)
			if err != nil {
				fmt.Fprintln(os.Stderr, "fego accessibility:", err)
			} else {
				w.accessPtr.Store(w.access)
			}
		}
	} else if w.accessReady != nil {
		<-w.accessReady
	}
	if a := w.accessPtr.Load(); a != nil {
		a.set(w.title, bounds, image.Point{}, nodes)
	} else if w.access != nil {
		w.access.set(w.title, bounds, image.Point{}, nodes)
	}
}
