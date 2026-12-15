//go:build !android && (amd64 || arm64)

package platform

import (
	"fmt"
	"image"
	"os"
	"strings"
	"unsafe"
)

// X11 remains the default during the native Wayland rollout.
func New(dispatch func()) (Backend, error) {
	switch mode := os.Getenv("FEGO_BACKEND"); mode {
	case "", "x11":
		return newX11(dispatch)
	case "wayland":
		b, err := newWayland(dispatch)
		if err == nil {
			return b, nil
		}
		fmt.Fprintln(os.Stderr, "fego: Wayland unavailable, falling back to X11:", err)
		x, xerr := newX11(dispatch)
		if xerr != nil {
			return nil, fmt.Errorf("Wayland: %v; X11: %w", err, xerr)
		}
		return x, nil
	default:
		return nil, fmt.Errorf("fego: unknown Linux backend %q", mode)
	}
}

func (b *xBackend) Backend() string { return "x11" }

func (b *xBackend) Configure(_ string, _ string, _ *image.NRGBA) error { return nil }

func (w *xWindow) setIdentity(o Options) {
	b := w.b
	if id := strings.ReplaceAll(o.AppID, "\x00", ""); id != "" {
		class := []byte(id + "\x00" + id + "\x00")
		xl.changeProperty(b.display, w.id, 67, 31, 8, 0, unsafe.Pointer(&class[0]), int32(len(class)))
	}
	if o.Icon == nil {
		return
	}
	width, height := o.Icon.Bounds().Dx(), o.Icon.Bounds().Dy()
	argb := make([]uintptr, 2+width*height)
	argb[0], argb[1] = uintptr(width), uintptr(height)
	for i := range width * height {
		p := o.Icon.Pix[4*i:]
		argb[2+i] = uintptr(p[3])<<24 | uintptr(p[0])<<16 | uintptr(p[1])<<8 | uintptr(p[2])
	}
	atom := xl.internAtom(b.display, "_NET_WM_ICON", 0)
	xl.changeProperty(b.display, w.id, atom, 6, 32, 0, unsafe.Pointer(&argb[0]), int32(len(argb)))
}

func (w *xWindow) Show() {
	xl.mapWindow(w.b.display, w.id)
	xl.flush(w.b.display)
}
func (w *xWindow) Hide() {
	xl.unmapWindow(w.b.display, w.id)
	xl.flush(w.b.display)
}
func (w *xWindow) Activate() {
	xl.mapWindow(w.b.display, w.id)
	w.wmMessage("_NET_ACTIVE_WINDOW", [5]int64{2})
}

func (w *xWindow) UseClientTitleBar() (func(int, int, int), func()) {
	b := w.b
	if xl.internAtom(b.display, "_NET_WM_MOVERESIZE", 1) == 0 {
		return nil, nil
	}
	motif := xl.internAtom(b.display, "_MOTIF_WM_HINTS", 0)
	hints := [5]uintptr{2} // MWM_HINTS_DECORATIONS, with no server decorations.
	xl.changeProperty(b.display, w.id, motif, motif, 32, 0, unsafe.Pointer(&hints), int32(len(hints)))
	xl.flush(b.display)
	return func(x, y, direction int) {
			var rootX, rootY int32
			var child uintptr
			if xl.translateCoordinates(b.display, w.id, b.root, int32(x), int32(y), &rootX, &rootY, &child) == 0 {
				return
			}
			xl.ungrabPointer(b.display, 0)
			w.wmMessage("_NET_WM_MOVERESIZE", [5]int64{int64(rootX), int64(rootY), int64(direction), 1, 1})
		}, func() {
			w.wmMessage("WM_CHANGE_STATE", [5]int64{3}) // IconicState
		}
}

func (w *xWindow) wmMessage(name string, data [5]int64) {
	b := w.b
	event := xClientEvent{
		xAny:    xAny{Kind: xClientMessage, Display: b.display, Window: w.id},
		Message: xl.internAtom(b.display, name, 0),
		Format:  32, Data: data,
	}
	var raw xEvent
	*(*xClientEvent)(unsafe.Pointer(&raw)) = event
	xl.sendEvent(b.display, b.root, 0, (1<<19)|(1<<20), &raw)
	xl.flush(b.display)
}
