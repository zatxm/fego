//go:build linux && !android && (amd64 || arm64)

package platform

import (
	"errors"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const waylandClipboardUTF8 = "text/plain;charset=utf-8"
const maxWaylandClipboard = 4 << 20

type waylandClipboard struct {
	b                             *waylandBackend
	device, source, selected, dnd uintptr
	offers                        map[uintptr]string
	text                          string
	pending, reading              bool
}

func (c *waylandClipboard) open() {
	if c.b.dataManager == 0 {
		return
	}
	c.offers = make(map[uintptr]string)
	c.device = wlNew(c.b.dataManager, wlDataDeviceManagerGetDataDevice, "wl_data_device", 0, c.b.seat)
	wlListen(c.device, c.event)
}

func (c *waylandClipboard) close() {
	wlDrop(c.source, wlDataSourceDestroy)
	for offer := range c.offers {
		wlDrop(offer, wlDataOfferDestroy)
	}
	wlRelease(c.device, wlDataDeviceRelease, 2)
	c.device, c.source, c.selected, c.dnd = 0, 0, 0, 0
	c.offers, c.text = nil, ""
	c.pending = false
}

func (c *waylandClipboard) dropOffer(offer uintptr) {
	if offer != 0 {
		wlDrop(offer, wlDataOfferDestroy)
		delete(c.offers, offer)
	}
}

func (c *waylandClipboard) event(_ uintptr, op uint32, a *uintptr) {
	switch op {
	case wlDataDeviceEvDataOffer:
		c.offers[*a] = ""
		wlListen(*a, func(offer uintptr, op uint32, a *uintptr) {
			if op != wlDataOfferEvOffer {
				return
			}
			mime := wlString(a)
			if mime == waylandClipboardUTF8 || (mime == "text/plain" && c.offers[offer] == "") {
				c.offers[offer] = mime
			}
		})
	case wlDataDeviceEvSelection:
		if c.selected != *a {
			c.dropOffer(c.selected)
			c.selected = *a
		}
	case wlDataDeviceEvEnter:
		c.dnd = wlArgs(a, 5)[4]
	case wlDataDeviceEvDrop, wlDataDeviceEvLeave:
		c.dropOffer(c.dnd)
		c.dnd = 0
	}
}

func (w *waylandWindow) SetClipboard(s string) {
	c := &w.b.clipboard
	if len(s) > maxWaylandClipboard {
		return
	}
	c.text, c.pending = s, true
	c.serial()
}

func (c *waylandClipboard) serial() {
	serial := c.b.input.serial
	if !c.pending || c.device == 0 || serial == 0 {
		return
	}
	c.pending = false
	old := c.source
	text := c.text
	c.source = wlNew(c.b.dataManager, wlDataDeviceManagerCreateDataSource, "wl_data_source", 0)
	wlListen(c.source, func(p uintptr, op uint32, a *uintptr) {
		switch op {
		case wlDataSourceEvSend:
			fd := int(int32(wlArgs(a, 2)[1]))
			go writeWaylandClipboard(fd, text)
		case wlDataSourceEvCancelled:
			if c.source == p {
				c.source = 0
			}
			wlDrop(p, wlDataSourceDestroy)
		}
	})
	wlRequestString(c.source, wlDataSourceOffer, waylandClipboardUTF8)
	wlRequestString(c.source, wlDataSourceOffer, "text/plain")
	wlRequest(c.device, wlDataDeviceSetSelection, c.source, uintptr(serial))
	wlDrop(old, wlDataSourceDestroy)
}

func writeWaylandClipboard(fd int, text string) {
	defer unix.Close(fd)
	if unix.SetNonblock(fd, true) != nil {
		return
	}
	data := []byte(text)
	deadline := time.Now().Add(time.Second)
	poll := [1]unix.PollFd{{Fd: int32(fd), Events: unix.POLLOUT}}
	for len(data) > 0 && time.Now().Before(deadline) {
		n, err := unix.Write(fd, data)
		if n > 0 {
			data = data[n:]
		}
		switch {
		case err == nil, errors.Is(err, unix.EINTR):
		case errors.Is(err, unix.EAGAIN):
			if _, err = unix.Poll(poll[:], max(0, int(time.Until(deadline)/time.Millisecond))); err != nil && !errors.Is(err, unix.EINTR) {
				return
			}
		default:
			return
		}
	}
}

func (w *waylandWindow) Clipboard() string {
	c := &w.b.clipboard
	if c.pending || c.source != 0 {
		return c.text
	}
	mime := c.offers[c.selected]
	if mime == "" || c.reading {
		return ""
	}
	var pipe [2]int
	if unix.Pipe2(pipe[:], unix.O_CLOEXEC) != nil {
		return ""
	}
	defer unix.Close(pipe[0])
	if unix.SetNonblock(pipe[0], true) != nil {
		unix.Close(pipe[1])
		return ""
	}
	wlRequestStringObject(c.selected, wlDataOfferReceive, mime, uintptr(pipe[1]))
	unix.Close(pipe[1])
	c.reading = true
	defer func() { c.reading = false }()
	poll := [2]unix.PollFd{{Fd: wl.fd(w.b.display), Events: unix.POLLIN}, {Fd: int32(pipe[0]), Events: unix.POLLIN}}
	deadline := time.Now().Add(time.Second)
	var result strings.Builder
	var bytes [8192]byte
	for time.Now().Before(deadline) && !w.closed {
		n, err := unix.Read(pipe[0], bytes[:])
		if n > 0 {
			if result.Len()+n > maxWaylandClipboard {
				return ""
			}
			result.Write(bytes[:n])
		}
		if err == nil {
			if n == 0 {
				return strings.ToValidUTF8(result.String(), "�")
			}
			continue
		}
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if !errors.Is(err, unix.EAGAIN) {
			return ""
		}
		if _, err = w.b.poll(poll[:], max(0, int(time.Until(deadline)/time.Millisecond))); err != nil {
			w.b.err = err
			w.b.Quit()
			return ""
		}
	}
	return ""
}
