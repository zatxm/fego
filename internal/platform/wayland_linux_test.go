//go:build linux && !android && (amd64 || arm64)

package platform

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

func TestWaylandPoller(t *testing.T) {
	var fds [2]unix.PollFd
	for i := range fds {
		fd, err := unix.Eventfd(0, unix.EFD_NONBLOCK|unix.EFD_CLOEXEC)
		if err != nil {
			t.Fatal(err)
		}
		defer unix.Close(fd)
		fds[i] = unix.PollFd{Fd: int32(fd), Events: unix.POLLIN}
	}
	p := newWaylandPoller(fds)
	if p == nil {
		t.Skip("runtime cannot poll epoll descriptors")
	}
	defer p.file.Close()
	check := func(timeout, count int, first, second int16) {
		t.Helper()
		n, err := p.wait(fds[:], timeout)
		if err != nil || n != count || fds[0].Revents != first || fds[1].Revents != second {
			t.Fatalf("wait(%d) returned %d, %v, events %+v", timeout, n, err, fds)
		}
	}
	check(1, 0, 0, 0)
	// A stale deadline must not swallow an immediate wake or display event.
	display := &waylandBackend{wakeFD: int(fds[0].Fd)}
	wake := &waylandBackend{wakeFD: int(fds[1].Fd)}
	display.Wake()
	wake.Wake()
	check(-1, 2, unix.POLLIN, unix.POLLIN)
	display.drainWake()
	check(1000, 1, 0, unix.POLLIN)
	wake.drainWake()
	check(1, 0, 0, 0)
	timer := time.AfterFunc(time.Millisecond, display.Wake)
	defer timer.Stop()
	check(1000, 1, unix.POLLIN, 0)
}

func TestWaylandFractionalPixels(t *testing.T) {
	for _, tc := range []struct{ size, scale, want int }{{1920, 160, 2560}, {1200, 160, 1600}, {100, 150, 125}, {13, 180, 20}, {16, 240, 32}} {
		if got := waylandPixels(tc.size, uint32(tc.scale)); got != tc.want {
			t.Errorf("%d at %d: got %d, want %d", tc.size, tc.scale, got, tc.want)
		}
	}
}

func TestWaylandRetainedScrollAndDamage(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 23, 21))
	for i := range src.Pix {
		src.Pix[i] = byte(i*13 + i/21)
	}
	dirty := image.Rect(3, 4, 18, 19)
	for _, dy := range []int{-6, 7} {
		frame := &image.RGBA{Pix: bytes.Clone(src.Pix), Stride: src.Stride, Rect: src.Rect}
		dst := dirty.Intersect(dirty.Add(image.Pt(0, dy)))
		moveWaylandPixels(frame, dst, dy)
		want := &image.RGBA{Pix: bytes.Clone(src.Pix), Stride: src.Stride, Rect: src.Rect}
		draw.Draw(want, dst, src, dst.Min.Sub(image.Pt(0, dy)), draw.Src)
		if !bytes.Equal(want.Pix, frame.Pix) {
			t.Fatalf("scroll %d changed retained pixels", dy)
		}
	}
	var pending wlDamage
	for i := range 100 {
		pending.add(image.Rect(i, 0, i+1, 1))
	}
	all := image.Rectangle{}
	for _, r := range pending.rects[:pending.count] {
		all = all.Union(r)
	}
	if all != image.Rect(0, 0, 100, 1) {
		t.Fatal("damage overflow lost updates", all)
	}
}

func TestWaylandKeyNamesAndRepeat(t *testing.T) {
	for k, want := range map[uintptr]string{0xff51: "ArrowLeft", 0xffff: "Delete", 0xff8d: "Enter", 0x20: "Space", 0x41: "a", 0x01004e2d: "中"} {
		if got := xKeyName(k); got != want {
			t.Errorf("%x: %q, want %q", k, got, want)
		}
	}
	i := waylandInput{repeatRate: 25}
	if i.timeout() != -1 {
		t.Fatal("idle keyboard must not poll")
	}
	now := time.Now()
	i.repeatAt = now
	i.repeat(now)
	if got := i.repeatAt.Sub(now); got != 40*time.Millisecond {
		t.Fatal("repeat interval", got)
	}
	i.repeat(now)
	if i.repeatAt.Sub(now) != 40*time.Millisecond {
		t.Fatal("emitted a repeat before its deadline")
	}
}

func TestWaylandDecorHit(t *testing.T) {
	w := waylandWindow{logical: image.Pt(400, 300)}
	for _, tc := range []struct {
		x, y float32
		want int
	}{
		{1, 1, xdgToplevelResizeEdgeTopLeft}, {399, 298, xdgToplevelResizeEdgeBottomRight}, {100, 20, decorTitle},
		{380, 20, decorClose}, {340, 20, decorMaximize}, {300, 20, decorMinimize}, {40, 100, decorContent},
	} {
		if got := w.decorHit(tc.x, tc.y); got != tc.want {
			t.Errorf("%v: got %d", tc, got)
		}
	}
	w.serverDecor = true
	if w.decorHit(1, 1) != decorContent {
		t.Fatal("server decorations consume content input")
	}
}

func TestWaylandDecorOutline(t *testing.T) {
	logo := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	logoColor := color.RGBA{16, 80, 200, 255}
	draw.Draw(logo, logo.Bounds(), image.NewUniform(logoColor), image.Point{}, draw.Src)
	for _, scale := range []uint32{120, 160, 240} {
		px := func(n int) int { return waylandPixels(n, scale) }
		w := waylandWindow{logical: image.Pt(400, 300), pixels: image.Pt(px(400), px(300)), scale: scale, titleIcon: logo}
		w.offset = image.Pt(px(wlResizeBorder), px(wlTitleHeight+wlResizeBorder))
		surface, border := color.RGBA{250, 250, 250, 255}, color.RGBA{229, 229, 229, 255}
		frame := image.NewRGBA(image.Rectangle{Max: w.pixels})
		for _, band := range w.decorBands() {
			w.paintDecorPixels(frame.SubImage(band).(*image.RGBA))
		}
		midX, midY := px(200), px(150)
		for _, tc := range []struct {
			x, y int
			want color.RGBA
		}{
			{midX, px(1) - 1, border}, {midX, px(1), surface},
			{px(1) - 1, midY, border}, {px(1), midY, surface},
			{w.pixels.X - px(1), midY, border}, {w.pixels.X - px(1) - 1, midY, surface},
			{midX, w.pixels.Y - px(1), border}, {midX, w.pixels.Y - px(1) - 1, surface},
			{midX, w.offset.Y - 1, border}, {midX, w.offset.Y, color.RGBA{}},
			{0, 0, color.RGBA{}}, {w.pixels.X - 1, 0, color.RGBA{}},
			{px(23), px(22), logoColor}, {px(23), px(15), surface},
			{px(wlCornerRadius), 0, border}, {0, px(wlCornerRadius), border},
			{0, w.pixels.Y - 1, border},
		} {
			if got := frame.RGBAAt(tc.x, tc.y); got != tc.want {
				t.Errorf("scale %d at (%d, %d): got %v, want %v", scale, tc.x, tc.y, got, tc.want)
			}
		}
		if w.decorHit(wlResizeBorder-1, 150) != xdgToplevelResizeEdgeLeft {
			t.Fatal("the full resize margin must remain interactive")
		}
		w.b = &waylandBackend{}
		w.paintDecor(frame)
		if frame.RGBAAt(0, 0).A != 0 || frame.RGBAAt(w.pixels.X-1, 0).A != 0 {
			t.Fatalf("scale %d: ARGB conversion lost transparent corners", scale)
		}
		w.maximized = true
		w.offset = image.Pt(0, px(wlTitleHeight))
		w.paintDecorPixels(frame)
		if frame.RGBAAt(0, 0) != surface || frame.RGBAAt(w.pixels.X-1, 0) != surface {
			t.Fatalf("scale %d: maximized title bar must reach the corners", scale)
		}
	}
}

func TestWaylandDecorDamage(t *testing.T) {
	b := &waylandBackend{}
	w := &waylandWindow{b: b, logical: image.Pt(400, 300), pixels: image.Pt(400, 300), scale: 120,
		offset: image.Pt(wlResizeBorder, wlTitleHeight+wlResizeBorder), decorDirty: decorFull}
	frame := image.NewRGBA(image.Rectangle{Max: w.pixels})
	bands := w.decorBands()
	checkUploads := func(want []image.Rectangle) {
		t.Helper()
		i := 0
		w.uploadDecor(func(img *image.RGBA) {
			if i >= len(want) || img.Rect != want[i] {
				t.Fatalf("unexpected upload %d: %v, want %v", i, img.Rect, want)
			}
			draw.Draw(frame, img.Rect, img, img.Rect.Min, draw.Src)
			i++
		})
		if i != len(want) || w.decorDirty != decorClean {
			t.Fatalf("uploaded %d bands, want %d, dirty=%d", i, len(want), w.decorDirty)
		}
	}
	w.decorMotion(380, 20)
	checkUploads(bands[:])
	w.shownFrame = true
	w.decorMotion(100, 20)
	checkUploads(bands[:1])
	w.decorButton(380, 20, 1, true, 0, 0)
	checkUploads(bands[:1])
	w.decorButton(100, 20, 1, false, 0, 0)
	checkUploads(bands[:1])
	w.SetDecorationColors(color.RGBA{1, 2, 3, 255}, color.RGBA{}, color.RGBA{}, color.RGBA{4, 5, 6, 255}, color.RGBA{})
	w.dirtyHeader()
	checkUploads(bands[:])

	// On an ARGB shm buffer, a second channel swap would corrupt untouched sides.
	frame.SetRGBA(0, 100, color.RGBA{6, 5, 4, 255})
	rest := frame.Pix[frame.PixOffset(0, w.offset.Y):]
	before := bytes.Clone(rest)
	w.decorMotion(380, 20)
	w.paintDecor(frame)
	if w.changed.count != 1 || w.changed.rects[0] != bands[0] || !bytes.Equal(rest, before) {
		t.Fatal("header damage affected the rest of the frame")
	}
	if b.decorFont != nil {
		t.Fatal("an empty title initialized the font system")
	}
}

func TestWaylandDecorFontShared(t *testing.T) {
	b := &waylandBackend{}
	title := image.NewRGBA(image.Rect(0, 0, 400, wlTitleHeight))
	paint := func() *waylandWindow {
		w := &waylandWindow{b: b, logical: image.Pt(400, 300), pixels: image.Pt(400, 300), scale: 120,
			offset: image.Pt(0, wlTitleHeight), maximized: true, title: "Test", titleIcon: image.NewNRGBA(image.Rect(0, 0, 4, 4))}
		w.paintDecorPixels(title)
		return w
	}
	w := paint()
	font := b.decorFont
	if font == nil || w.titleIconRaster == nil {
		t.Fatal("missing title resources")
	}
	defer font.Close()
	w.Close()
	if w.titleIconRaster != nil || b.decorFont != font {
		t.Fatal("closing the window should release its raster and keep the shared font")
	}
	paint().Close()
	if b.decorFont != font {
		t.Fatal("second window replaced the shared font")
	}
}

func TestWaylandSurroundingText(t *testing.T) {
	large := bytes.Repeat([]byte("汉字"), 3000)
	s, a, c, r := waylandSurrounding(string(large), 3000, 3002, false)
	if len(s) > 4000 || a < 0 || c > a+6 || a > len(s) || c > len(s) || s[a:c] != "汉字" || r <= 0 {
		t.Fatalf("invalid IME context %d %d %d %d", len(s), a, c, r)
	}
	if s, _, _, _ := waylandSurrounding("secret", 0, 6, true); s != "" {
		t.Fatal("published password text")
	}
}

func waylandTestDisplay(t *testing.T) {
	t.Helper()
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		return
	}
	weston, err := exec.LookPath("weston")
	if err != nil {
		t.Skip("no dedicated Wayland display or Weston executable")
	}
	dir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", dir)
	t.Setenv("WAYLAND_DISPLAY", "fego-test")
	cmd := exec.Command(weston, "--backend=headless", "--renderer=pixman", "--no-config", "--socket=fego-test", "--idle-time=0", "--log="+filepath.Join(dir, "weston.log"))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if info, err := os.Stat(filepath.Join(dir, "fego-test")); err == nil && info.Mode()&os.ModeSocket != 0 {
			return
		}
	}
	log, _ := os.ReadFile(filepath.Join(dir, "weston.log"))
	t.Fatalf("Weston did not open the test display: %s", log)
}

func TestWaylandNative(t *testing.T) {
	if os.Getenv("FEGO_WAYLAND_TEST") != "1" {
		t.Skip("set FEGO_WAYLAND_TEST=1 with a dedicated Wayland display")
	}
	waylandTestDisplay(t)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var b *waylandBackend
	var w *waylandWindow
	stage := 0
	posts := make(chan struct{}, 1)
	send := func() { posts <- struct{}{}; b.Wake() }
	native, err := newWayland(func() {
		select {
		case <-posts:
			switch stage {
			case 1:
				if !w.PresentationReady() {
					time.AfterFunc(8*time.Millisecond, send)
					return
				}
				if !w.ScrollPixels(image.Rect(2, 2, 35, 40), image.Pt(0, 2)) {
					t.Error("retained scroll rejected")
					b.Quit()
					return
				}
				buf := w.painting
				w.PresentDirect([]image.Rectangle{image.Rect(3, 3, 7, 5)}, func(dst *image.RGBA, r image.Rectangle) {
					draw.Draw(dst, r, image.NewUniform(color.RGBA{90, 40, 20, 255}), image.Point{}, draw.Src)
				})
				if w.front != buf || w.frame == 0 || w.changed.count != 2 {
					t.Error("partial update did not submit both damage rectangles")
				}
				if w.ClientDecorations() {
					w.SetTitle("Updated title")
					if w.decorDirty != decorHeader {
						t.Error("title change should repaint only the header")
					}
				}
				stage = 4
				go send()
			case 4:
				if !w.PresentationReady() {
					time.AfterFunc(8*time.Millisecond, send)
					return
				}
				// A released idle frame must repaint everything, not only new damage.
				w.releaseIdle()
				if w.front != nil || w.buffers != [2]*waylandBuffer{} {
					t.Error("idle release kept a frame buffer")
				}
				var painted []image.Rectangle
				w.PresentDirect([]image.Rectangle{image.Rect(3, 3, 7, 5)}, func(dst *image.RGBA, r image.Rectangle) {
					painted = append(painted, r)
					draw.Draw(dst, r, image.NewUniform(color.RGBA{23, 50, 90, 255}), image.Point{}, draw.Src)
				})
				if len(painted) != 1 || painted[0] != w.contentPixels() || w.front == nil || w.released {
					t.Errorf("repaint after idle release covered %v", painted)
				}
				stage = 2
				w.Hide()
				if w.front != nil || w.frame != 0 || !w.hidden {
					t.Error("hide retained Wayland buffers")
				}
				w.Show()
			default:
			}
		default:
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	b = native.(*waylandBackend)
	defer func() {
		if b.wakeFD >= 0 {
			b.release()
		}
	}()
	win, err := b.Open(Options{Title: "Fego native smoke", AppID: "org.fego.test", Width: 120, Height: 90, Minimum: image.Pt(100, 70)}, func(e Event) {
		if e.Kind != Resize {
			return
		}
		if e.Scale < 1 || e.Width < 120 || e.Height < 90 {
			t.Errorf("invalid size event %+v", e)
		}
		content := image.Rect(0, 0, e.Width, e.Height)
		if !w.PresentDirect([]image.Rectangle{content}, func(dst *image.RGBA, r image.Rectangle) {
			draw.Draw(dst, r, image.NewUniform(color.RGBA{23, 50, 90, 255}), image.Point{}, draw.Src)
		}) {
			t.Error("failed to paint configured window")
		}
		if w.front == nil || w.front.content.Rect != content {
			t.Error("native backing dimensions differ from client size")
		} else if !w.serverDecor && !w.maximized && !w.tiled && w.front.img.RGBAAt(0, 0).A != 0 {
			t.Error("Wayland shared memory frame lost the rounded corner")
		}
		if stage == 0 {
			stage = 1
			go send()
		} else if stage == 2 {
			stage = 3
			b.Quit()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	w = win.(*waylandWindow)
	deadline := time.Now().Add(5 * time.Second)
	for !b.quit && time.Now().Before(deadline) {
		for w := range b.windows {
			w.service()
		}
		_, err = b.poll(b.pollFDs[:], 50)
		if err != nil {
			t.Fatal(err)
		}
		if b.pollFDs[1].Revents != 0 {
			b.drainWake()
			b.dispatch()
		}
	}
	if stage != 3 {
		t.Fatalf("Wayland smoke stopped at stage %d", stage)
	}
}

func TestWaylandEGL(t *testing.T) {
	if os.Getenv("FEGO_WAYLAND_GL_TEST") != "1" {
		t.Skip("set FEGO_WAYLAND_GL_TEST=1 to require hardware EGL on the test compositor")
	}
	waylandTestDisplay(t)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	n, err := newWayland(nil)
	if err != nil {
		t.Fatal(err)
	}
	b := n.(*waylandBackend)
	defer b.release()
	frames := 0
	var w *waylandWindow
	win, err := b.Open(Options{Title: "Fego EGL smoke", Width: 360, Height: 300}, func(ev Event) {
		if ev.Kind != Resize {
			return
		}
		if !w.GPUActive() {
			t.Error("hardware OpenGL not active")
			b.Quit()
			return
		}
		buf := image.NewRGBA(image.Rect(0, 0, ev.Width, ev.Height))
		draw.Draw(buf, buf.Rect, image.NewUniform(color.RGBA{100, 50, 20, 255}), image.Point{}, draw.Src)
		drawFrame := func(upload func(*image.RGBA)) { upload(buf) }
		if !w.PresentGPURegions(buf.Rect.Size(), drawFrame) {
			t.Error("EGL frame failed")
			b.Quit()
			return
		}
		frames++
	})
	if err != nil {
		t.Fatal(err)
	}
	w = win.(*waylandWindow)
	w.SetGPUEnabled(true)
	for deadline := time.Now().Add(5 * time.Second); !b.quit && time.Now().Before(deadline); {
		w.service()
		if _, err := b.poll(b.pollFDs[:1], 30); err != nil {
			t.Fatal(err)
		}
		if frames > 0 && w.frame == 0 {
			p := w.graphics.renderer
			if p.size != w.pixels {
				t.Error("texture size differs from physical frame size")
			}
			if w.cornerRadius() != 0 {
				ctx := p.ctx.(*eglContext)
				p.fullDamage = true
				if !ctx.MakeCurrent() || !ctx.drawBackBuffer(p) {
					t.Fatal("could not draw the EGL back buffer")
				}
				p.bindFramebuffer(0x8ca8, 0) // GL_READ_FRAMEBUFFER
				var readPixel func(x, y, width, height int32, format, kind uint32, pixel *[4]byte)
				purego.RegisterFunc(&readPixel, ctx.Proc("glReadPixels"))
				var corner, center [4]byte
				readPixel(0, int32(w.pixels.Y-1), 1, 1, 0x1908, 0x1401, &corner)
				readPixel(int32(w.pixels.X/2), int32(w.pixels.Y-1), 1, 1, 0x1908, 0x1401, &center)
				if corner[3] != 0 || center[3] != 255 {
					t.Errorf("EGL back buffer alpha is not rounded: corner %v, center %v", corner, center)
				}
			}
			checkEGLScrollPixels(t, &w.graphics)
			if !w.SetGPUEnabled(false) || w.GPUActive() {
				t.Error("could not switch to CPU presentation")
			}
			display := b.eglDisplay
			if display == 0 || b.eglWindows != 0 || b.eglIdleAt.IsZero() || b.timeout() < 0 {
				t.Fatal("missing EGL release deadline")
			}
			b.expireEGL(b.eglIdleAt.Add(-time.Millisecond))
			if b.eglDisplay != display || !w.SetGPUEnabled(true) || !w.GPUActive() || !b.eglIdleAt.IsZero() || b.eglWindows != 1 {
				t.Fatal("failed to resume an idle EGL display")
			}
			if !w.SetGPUEnabled(false) {
				t.Fatal("second switch failed")
			}
			b.expireEGL(b.eglIdleAt)
			if b.eglDisplay != 0 || !b.eglIdleAt.IsZero() {
				t.Fatal("idle EGL display was retained")
			}
			if !w.SetGPUEnabled(true) || !w.GPUActive() {
				t.Fatal("failed to reopen EGL after expiry")
			}
			return
		}
	}
	t.Fatal("Wayland EGL frame did not reach the compositor")
}

func checkEGLScrollPixels(t *testing.T, gpu *gpuState) {
	t.Helper()
	p := gpu.renderer
	want := image.NewRGBA(image.Rectangle{Max: p.size})
	for y := range p.size.Y {
		for x := range p.size.X {
			want.SetRGBA(x, y, color.RGBA{uint8(x), uint8(y), uint8(x * y), 255})
		}
	}
	p.uploadRegion(want)
	var read func(int32, int32, int32, int32, uint32, uint32, *byte)
	purego.RegisterFunc(&read, p.ctx.Proc("glReadPixels"))
	got := make([]byte, len(want.Pix))
	check := func(step int) {
		p.fullDamage = true
		if !p.drawFrame() {
			t.Fatalf("scroll step %d failed to draw", step)
		}
		p.bindFramebuffer(0x8ca8, 0)
		read(0, 0, int32(p.size.X), int32(p.size.Y), 0x1908, 0x1401, &got[0])
		for y := range p.size.Y {
			i, j := y*want.Stride, (p.size.Y-1-y)*want.Stride
			if !bytes.Equal(got[j:j+want.Stride], want.Pix[i:i+want.Stride]) {
				t.Fatalf("scroll step %d differs from CPU at row %d", step, y)
			}
		}
	}
	r := image.Rect(9, 11, 341, 279)
	// Compare the queued rotation with an immediate CPU copy. Include
	// uploads that replace all, some or none of the newly exposed pixels.
	scroll := func(dy int) {
		delta := image.Pt(0, dy)
		if !gpu.scroll(r, delta) {
			t.Fatalf("rejected scroll by %d", dy)
		}
		dst := r.Intersect(r.Add(delta))
		draw.Draw(want, dst, want, dst.Min.Sub(delta), draw.Src)
	}
	for i, dy := range []int{19, -7, 124, 128, -127, -12} {
		scroll(dy)
		if p.edgeShift != dy {
			t.Fatal("scroll copied the edge before the first upload")
		}
		edge := r
		if dy > 0 {
			edge.Max.Y = edge.Min.Y + dy
		} else {
			edge.Min.Y = edge.Max.Y + dy
		}
		if i%2 != 0 {
			edge.Min.X += 22
		}
		draw.Draw(want, edge, image.NewUniform(color.RGBA{uint8(i), 17, 93, 255}), image.Point{}, draw.Src)
		p.uploadRegion(want.SubImage(edge).(*image.RGBA))
		check(-i - 1)
	}
	scroll(-37)
	scroll(23)
	check(-7)
	viewport := r
	for i, dy := range []int{134, -140, 215, -203, want.Rect.Dy()/2 + 1} {
		if i == 4 {
			// A different viewport crosses the boundaries of the row mapping.
			r = want.Rect
		}
		scroll(dy)
		check(-8 - i)
		if p.scratch != 0 {
			t.Fatal("a disjoint page jump allocated a scratch texture")
		}
	}
	r = viewport
	for i, dy := range []int{-8, -128, -128, -9, 27, 130, -130, 12, -17, 220, -15} {
		if i == 7 {
			if p.scratch != 0 {
				t.Fatal("steady scrolling allocated a scratch texture")
			}
			r = want.Rect
		}
		scroll(dy)
		check(i)
		// A strided upload across both the viewport and its wrap point.
		patch := image.Rect(5, 7, 31, 284)
		draw.Draw(want, patch, image.NewUniform(color.RGBA{uint8(i), 45, 78, 255}), image.Point{}, draw.Src)
		p.uploadRegion(want.SubImage(patch).(*image.RGBA))
		check(i)
	}
	if err := p.shader(FrameFragmentDefault + "\n"); err != nil {
		t.Fatal(err)
	}
	check(11)
}

func TestWaylandIdleReleaseDeadline(t *testing.T) {
	at := time.Now()
	window := func(change func(*waylandWindow)) *waylandWindow {
		w := &waylandWindow{direct: true, lastCommit: at}
		w.buffers[0] = &waylandBuffer{}
		w.front = w.buffers[0]
		change(w)
		return w
	}
	if got := window(func(*waylandWindow) {}).idleDeadline(); !got.Equal(at.Add(waylandIdleRelease)) {
		t.Fatalf("idle background frame deadline %v", got)
	}
	for name, change := range map[string]func(*waylandWindow){
		"focused window":      func(w *waylandWindow) { w.activated = true },
		"compositor holds it": func(w *waylandWindow) { w.front.busy = true },
		"frame pending":       func(w *waylandWindow) { w.frame = 1 },
		"painting":            func(w *waylandWindow) { w.painting = w.front },
		"partial-only host":   func(w *waylandWindow) { w.direct = false },
		"already released":    func(w *waylandWindow) { w.front = nil },
		"hidden or suspended": func(w *waylandWindow) { w.suspended = true },
		"closed window":       func(w *waylandWindow) { w.closed = true },
	} {
		if got := window(change).idleDeadline(); !got.IsZero() {
			t.Errorf("%s: released at %v", name, got)
		}
	}
}

func TestWaylandSpareReleaseDeadline(t *testing.T) {
	at := time.Now()
	window := func(change func(*waylandWindow)) *waylandWindow {
		front := &waylandBuffer{busy: true, valid: true}
		spare := &waylandBuffer{}
		w := &waylandWindow{activated: true, direct: true, lastCommit: at, front: front}
		w.buffers[0], w.buffers[1] = front, spare
		change(w)
		return w
	}
	w := window(func(*waylandWindow) {})
	if got := w.idleDeadline(); !got.IsZero() {
		t.Fatalf("activated window reported idleDeadline %v", got)
	}
	if got := w.spareDeadline(); !got.Equal(at.Add(waylandSpareRelease)) {
		t.Fatalf("spare deadline = %v, want %v", got, at.Add(waylandSpareRelease))
	}
	for name, change := range map[string]func(*waylandWindow){
		"spare busy":    func(w *waylandWindow) { w.buffers[1].busy = true },
		"no spare":      func(w *waylandWindow) { w.buffers[1] = nil },
		"painting":      func(w *waylandWindow) { w.painting = w.front },
		"no front":      func(w *waylandWindow) { w.front = nil },
		"closed window": func(w *waylandWindow) { w.closed = true },
	} {
		if got := window(change).spareDeadline(); !got.IsZero() {
			t.Errorf("%s: spare released at %v", name, got)
		}
	}
}

func TestWaylandBeginBufferSkipDamage(t *testing.T) {
	rect := image.Rect(0, 0, 20, 20)
	frontImg := image.NewRGBA(rect)
	backImg := image.NewRGBA(rect)
	for i := 0; i < len(frontImg.Pix); i += 4 {
		frontImg.Pix[i], frontImg.Pix[i+1], frontImg.Pix[i+2], frontImg.Pix[i+3] = 200, 100, 50, 255
		backImg.Pix[i], backImg.Pix[i+1], backImg.Pix[i+2], backImg.Pix[i+3] = 9, 9, 9, 9
	}
	front := &waylandBuffer{img: *frontImg, busy: true, valid: true}
	back := &waylandBuffer{img: *backImg}
	w := &waylandWindow{
		configured: true,
		pixels:     rect.Size(),
		front:      front,
	}
	w.buffers[0], w.buffers[1] = front, back
	skip := image.Rect(4, 5, 12, 13)
	got := w.beginBufferSkip([]image.Rectangle{skip})
	if got != back {
		t.Fatalf("expected back buffer, got %p", got)
	}
	if p := got.img.RGBAAt(2, 2); p != (color.RGBA{200, 100, 50, 255}) {
		t.Fatalf("retained pixel outside damage = %v, want front copy", p)
	}
	if p := got.img.RGBAAt(6, 7); p != (color.RGBA{9, 9, 9, 9}) {
		t.Fatalf("damaged pixel copied unnecessarily: got %v, want untouched 9", p)
	}
}

func TestWaylandEGLIdleDeadline(t *testing.T) {
	b := &waylandBackend{eglWindows: 2}
	b.retireEGLContext()
	if !b.eglIdleAt.IsZero() {
		t.Fatal("another window is still rendering")
	}
	b.retireEGLContext()
	if b.eglIdleAt.IsZero() || b.timeout() < 0 {
		t.Fatal("no deadline after last context")
	}
	b.expireEGL(b.eglIdleAt)
	if !b.eglIdleAt.IsZero() {
		t.Fatal("expired deadline causes busy polling")
	}
}
