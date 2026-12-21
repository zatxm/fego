//go:build linux && !android && (amd64 || arm64)

package platform

import (
	"errors"
	"fmt"
	"image"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/ebitengine/purego"
	fonttext "github.com/zatxm/fego/v26/internal/text"
	"golang.org/x/sys/unix"
)

type waylandBackend struct {
	display, registry                                             uintptr
	compositor, shm, shell                                        uintptr
	viewporter, fractional, cursorManager, decoration, activation uintptr
	seat, dataManager, textManager                                uintptr
	globals                                                       map[uint32]uintptr
	outputs                                                       map[uintptr]uint32
	surfaces                                                      map[uintptr]*waylandWindow
	windows                                                       map[*waylandWindow]struct{}
	shmRGBA                                                       bool
	decorFont                                                     *fonttext.System
	dispatch                                                      func()
	pollFDs                                                       [2]unix.PollFd
	poller                                                        *waylandPoller
	eglDisplay                                                    uintptr
	eglWindows                                                    int
	eglIdleAt                                                     time.Time
	wakeMu                                                        sync.Mutex
	wakeFD                                                        int
	quit                                                          bool
	err                                                           error
	input                                                         waylandInput
	clipboard                                                     waylandClipboard
	ime                                                           waylandIME
}

func newWayland(dispatch func()) (Backend, error) {
	if err := loadWayland(); err != nil {
		return nil, err
	}
	display := wl.connect(nil)
	if display == 0 {
		return nil, errors.New("connect to Wayland display")
	}
	wake, err := unix.Eventfd(0, unix.EFD_CLOEXEC|unix.EFD_NONBLOCK)
	if err != nil {
		wl.disconnect(display)
		return nil, err
	}
	b := &waylandBackend{
		display: display, dispatch: dispatch, wakeFD: wake,
		pollFDs: [2]unix.PollFd{{Fd: wl.fd(display), Events: unix.POLLIN}, {Fd: int32(wake), Events: unix.POLLIN}},
		globals: make(map[uint32]uintptr), outputs: make(map[uintptr]uint32), surfaces: make(map[uintptr]*waylandWindow), windows: make(map[*waylandWindow]struct{}),
	}
	b.input.b, b.clipboard.b, b.ime.b = b, b, b
	b.registry = wlNew(display, wlDisplayGetRegistry, "wl_registry", 0)
	wlListen(b.registry, b.registryEvent)
	if wl.roundtrip(display) < 0 || b.compositor == 0 || b.shm == 0 || b.shell == 0 {
		b.release()
		return nil, errors.New("Wayland requires wl_compositor version 4, wl_shm and xdg_wm_base")
	}
	if b.seat != 0 {
		if err := loadXKB(); err != nil {
			b.release()
			return nil, err
		}
		b.startSeat()
	}
	if wl.roundtrip(display) < 0 {
		err := b.connectionError()
		b.release()
		return nil, err
	}
	b.poller = newWaylandPoller(b.pollFDs)
	return b, nil
}

func (b *waylandBackend) registryEvent(_ uintptr, op uint32, raw *uintptr) {
	if op == wlRegistryEvGlobalRemove {
		n := uint32(*raw)
		p := b.globals[n]
		if _, found := b.outputs[p]; found {
			for w := range b.windows {
				delete(w.entered, p)
				w.needsConfigure = w.configured
			}
			delete(b.outputs, p)
			delete(b.globals, n)
			wlRelease(p, wlOutputRelease, 3)
		}
		if p != 0 && p == b.seat {
			b.input.close()
			b.ime.close()
			b.clipboard.close()
			wlRelease(p, wlSeatRelease, 5)
			delete(b.globals, n)
			b.seat = 0
		}
		return
	}
	a := wlArgs(raw, 3)
	name := wlString(&a[1])
	ver := uint32(a[2])
	bind := func(limit uint32) uintptr {
		p := wlBind(b.registry, a[0], name, min(ver, limit))
		b.globals[uint32(a[0])] = p
		return p
	}
	switch name {
	case "wl_compositor":
		if b.compositor == 0 && ver >= 4 {
			b.compositor = bind(6)
		}
	case "wl_shm":
		if b.shm == 0 {
			b.shm = bind(1)
			wlListen(b.shm, func(_ uintptr, op uint32, a *uintptr) {
				if op == wlShmEvFormat && *a == wlShmFormatAbgr8888 {
					b.shmRGBA = true
				}
			})
		}
	case "xdg_wm_base":
		if b.shell == 0 {
			b.shell = bind(6)
			wlListen(b.shell, func(p uintptr, op uint32, a *uintptr) {
				if op == xdgWmBaseEvPing {
					wlRequest(p, xdgWmBasePong, *a)
				}
			})
		}
	case "wl_seat":
		if b.seat == 0 {
			b.seat = bind(8)
			if b.input.started && loadXKB() == nil {
				b.startSeat()
			}
		}
	case "wl_output":
		p := bind(4)
		b.outputs[p] = 1
		wlListen(p, func(proxy uintptr, op uint32, a *uintptr) {
			if op == wlOutputEvScale {
				b.outputs[proxy] = uint32(max(1, min(8, int32(*a))))
				for w := range b.windows {
					if w.entered[proxy] {
						w.needsConfigure = w.configured
					}
				}
			}
		})
	case "wp_viewporter":
		b.viewporter = bind(1)
	case "wp_fractional_scale_manager_v1":
		b.fractional = bind(1)
	case "wp_cursor_shape_manager_v1":
		b.cursorManager = bind(1)
	case "zxdg_decoration_manager_v1":
		b.decoration = bind(1)
	case "xdg_activation_v1":
		b.activation = bind(1)
	case "wl_data_device_manager":
		b.dataManager = bind(3)
	case "zwp_text_input_manager_v3":
		b.textManager = bind(1)
	}
}

func (b *waylandBackend) startSeat() {
	b.input.started = true
	wlListen(b.seat, b.input.seatEvent)
	b.clipboard.open()
	b.ime.open()
}

func (b *waylandBackend) Backend() string                                  { return "wayland" }
func (b *waylandBackend) Configure(_, _ string, _ *image.NRGBA) error      { return nil }
func (b *waylandBackend) NewTray(s TrayState, f func(int32)) (Tray, error) { return newLinuxTray(s, f) }

func (b *waylandBackend) Wake() {
	b.wakeMu.Lock()
	defer b.wakeMu.Unlock()
	if b.wakeFD >= 0 {
		var counter = [8]byte{1}
		_, _ = unix.Write(b.wakeFD, counter[:])
	}
}

func (b *waylandBackend) drainWake() {
	var counter [8]byte
	_, _ = unix.Read(b.wakeFD, counter[:])
}

func (b *waylandBackend) Quit() { b.quit = true; b.Wake() }

func (b *waylandBackend) Run() error {
	defer b.release()
	for !b.quit {
		if _, err := b.poll(b.pollFDs[:], b.timeout()); err != nil {
			return err
		}
		if b.pollFDs[1].Revents&unix.POLLIN != 0 {
			b.drainWake()
			if b.dispatch != nil {
				b.dispatch()
			}
		}
		now := time.Now()
		b.expireEGL(now)
		b.input.repeat(now)
		b.ime.update()
		for w := range b.windows {
			w.service()
		}
	}
	return b.err
}

// timeout returns the earliest backend timer in milliseconds, or -1.
func (b *waylandBackend) timeout() int {
	t := b.input.timeout()
	earliest := func(ms int) {
		if ms >= 0 && (t < 0 || ms < t) {
			t = ms
		}
	}
	deadline := func(at time.Time) {
		if !at.IsZero() {
			earliest(int(max(0, (time.Until(at)+time.Millisecond-1)/time.Millisecond)))
		}
	}
	earliest(b.ime.timeout())
	deadline(b.eglIdleAt)
	for w := range b.windows {
		deadline(w.idleDeadline())
		deadline(w.spareDeadline())
		deadline(w.graphics.scratchDeadline())
		deadline(w.gpuDecorIdleAt)
	}
	return t
}

func (b *waylandBackend) connectionError() error {
	return fmt.Errorf("Wayland connection: %w", unix.Errno(wl.errorCode(b.display)))
}

// The caller supplies one display fd and any extra fds to service. Clipboard
// reads use the same prepare/read pairing while waiting for the sender's pipe.
func (b *waylandBackend) poll(fds []unix.PollFd, timeout int) (int, error) {
	for wl.prepare(b.display) < 0 {
		if wl.dispatch(b.display) < 0 {
			return 0, b.connectionError()
		}
	}
	fds[0].Events = unix.POLLIN
	if r, _, _ := purego.SyscallN(wl.flush, b.display); int32(r) < 0 {
		if wl.errorCode(b.display) != 0 {
			wl.cancel(b.display)
			return 0, b.connectionError()
		}
		fds[0].Events |= unix.POLLOUT
	}
	var n int
	var err error
	if b.poller != nil && len(fds) == 2 && &fds[0] == &b.pollFDs[0] && fds[0].Events == unix.POLLIN && timeout != 0 {
		n, err = b.poller.wait(fds, timeout)
	} else {
		// Clipboard pipes and a blocked Wayland flush have different events.
		n, err = unix.Poll(fds, timeout)
	}
	if err != nil {
		wl.cancel(b.display)
		if errors.Is(err, unix.EINTR) {
			return 0, nil
		}
		return 0, err
	}
	if fds[0].Revents&(unix.POLLIN|unix.POLLERR|unix.POLLHUP) != 0 {
		if wl.read(b.display) < 0 {
			return 0, b.connectionError()
		}
		if wl.dispatch(b.display) < 0 {
			return 0, b.connectionError()
		}
	} else {
		wl.cancel(b.display)
	}
	return n, nil
}

// Let Go park the UI goroutine while waiting for either the display or a
// posted task. A blocking poll keeps the runtime monitoring a long syscall.
type waylandPoller struct {
	file     *os.File
	raw      syscall.RawConn
	ready    func(uintptr) bool
	events   [2]unix.EpollEvent
	n        int
	err      error
	deadline bool
}

func newWaylandPoller(fds [2]unix.PollFd) *waylandPoller {
	fd, err := unix.EpollCreate1(unix.EPOLL_CLOEXEC)
	if err != nil {
		return nil
	}
	for i, f := range fds {
		ev := unix.EpollEvent{Events: unix.EPOLLIN, Fd: int32(i)}
		if unix.EpollCtl(fd, unix.EPOLL_CTL_ADD, int(f.Fd), &ev) != nil {
			unix.Close(fd)
			return nil
		}
	}
	if unix.SetNonblock(fd, true) != nil {
		unix.Close(fd)
		return nil
	}
	file := os.NewFile(uintptr(fd), "wayland-poll")
	raw, err := file.SyscallConn()
	if err != nil || file.SetReadDeadline(time.Time{}) != nil {
		file.Close()
		return nil
	}
	p := &waylandPoller{file: file, raw: raw}
	p.ready = func(fd uintptr) bool {
		p.n, p.err = unix.EpollWait(int(fd), p.events[:], 0)
		return p.n > 0 || p.err != nil
	}
	return p
}

func (p *waylandPoller) wait(fds []unix.PollFd, timeout int) (int, error) {
	fds[0].Revents, fds[1].Revents = 0, 0
	if timeout >= 0 || p.deadline {
		var deadline time.Time
		if timeout >= 0 {
			deadline = time.Now().Add(time.Duration(timeout) * time.Millisecond)
		}
		if err := p.file.SetReadDeadline(deadline); err != nil {
			return 0, err
		}
		p.deadline = timeout >= 0
	}
	if err := p.raw.Read(p.ready); err != nil {
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return 0, nil
		}
		return 0, err
	}
	if p.err != nil {
		return 0, p.err
	}
	for _, ev := range p.events[:p.n] {
		fds[ev.Fd].Revents = int16(ev.Events)
	}
	return p.n, nil
}

func (b *waylandBackend) closeDecorFont() {
	if b.decorFont != nil {
		b.decorFont.Close()
		b.decorFont = nil
	}
}

func (b *waylandBackend) release() {
	for w := range b.windows {
		w.Close()
	}
	b.closeDecorFont()
	b.releaseEGL()
	b.ime.close()
	b.clipboard.close()
	b.input.close()
	for _, p := range b.globals {
		wlForget(p)
	}
	wlForget(b.registry)
	if b.poller != nil {
		b.poller.file.Close()
		b.poller = nil
	}
	wl.disconnect(b.display)
	b.wakeMu.Lock()
	unix.Close(b.wakeFD)
	b.wakeFD = -1
	b.wakeMu.Unlock()
}
