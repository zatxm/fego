//go:build linux && !android && (amd64 || arm64)

package platform

//go:generate go run ../wlgen

import (
	"fmt"
	"runtime"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

type wlMessageSpec struct {
	name, signature string
	types           []string
}

type wlInterfaceSpec struct {
	name             string
	version          int32
	requests, events []wlMessageSpec
}

// The layout of these types matches wayland-util.h on the supported 64-bit targets.
type wlInterface struct {
	name                 *byte
	version, methodCount int32
	methods              *wlMessage
	eventCount           int32
	events               *wlMessage
}

type wlMessage struct {
	name, signature *byte
	types           **wlInterface
}

type wlArray struct {
	size, alloc uintptr
	data        unsafe.Pointer
}

var wl struct {
	connect        func(*byte) uintptr
	disconnect     func(uintptr)
	fd             func(uintptr) int32
	prepare        func(uintptr) int32
	read           func(uintptr) int32
	cancel         func(uintptr)
	dispatch       func(uintptr) int32
	roundtrip      func(uintptr) int32
	errorCode      func(uintptr) int32
	flush, marshal uintptr
	destroy        func(uintptr)
	version        func(uintptr) uint32
	addDispatcher  func(uintptr, uintptr, uintptr, uintptr) int32
	interfaces     map[string]*wlInterface
	callback       uintptr
}

const wlFrameDone = ^uint32(0)

type wlHandler func(uintptr, uint32, *uintptr)

var wlHandlers sync.Map

var loadWayland = sync.OnceValue(func() error {
	h, err := purego.Dlopen("libwayland-client.so.0", purego.RTLD_LOCAL|purego.RTLD_NOW)
	if err != nil {
		return err
	}
	for _, s := range []struct {
		symbol string
		dst    any
	}{
		{"wl_display_connect", &wl.connect}, {"wl_display_disconnect", &wl.disconnect},
		{"wl_display_get_fd", &wl.fd}, {"wl_display_prepare_read", &wl.prepare},
		{"wl_display_read_events", &wl.read}, {"wl_display_cancel_read", &wl.cancel},
		{"wl_display_dispatch_pending", &wl.dispatch}, {"wl_display_roundtrip", &wl.roundtrip},
		{"wl_display_get_error", &wl.errorCode}, {"wl_display_flush", &wl.flush},
		{"wl_proxy_get_version", &wl.version}, {"wl_proxy_destroy", &wl.destroy},
		{"wl_proxy_add_dispatcher", &wl.addDispatcher}, {"wl_proxy_marshal_array_flags", &wl.marshal},
	} {
		addr, e := purego.Dlsym(h, s.symbol)
		if e != nil {
			return e
		}
		if ptr, ok := s.dst.(*uintptr); ok {
			*ptr = addr
		} else {
			purego.RegisterFunc(s.dst, addr)
		}
	}
	if err := initWLInterfaces(); err != nil {
		return err
	}
	wl.callback = purego.NewCallback(func(owner uintptr, proxy uintptr, op uint32, _ uintptr, args *uintptr) int32 {
		key := proxy
		if owner != 0 {
			key, op = owner, wlFrameDone
		}
		if f, ok := wlHandlers.Load(key); ok {
			f.(wlHandler)(proxy, op, args)
		}
		return 0
	})
	return nil
})

// C retains these pointers for the life of its proxies. Use a single mapping
// outside the Go heap, including strings and type tables referenced by C.
func initWLInterfaces() error {
	var size uintptr
	for _, i := range wlSpecs {
		size += unsafe.Sizeof(wlInterface{}) + wlAligned(len(i.name)+1)
		for _, rows := range [][]wlMessageSpec{i.requests, i.events} {
			for _, row := range rows {
				size += unsafe.Sizeof(wlMessage{}) + 8*uintptr(len(row.types)) + wlAligned(len(row.name)+1) + wlAligned(len(row.signature)+1)
			}
		}
	}
	mem, err := unix.Mmap(-1, 0, int(size), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE|unix.MAP_ANON)
	if err != nil {
		return err
	}
	alloc := func(n uintptr) unsafe.Pointer {
		if n == 0 {
			return nil
		}
		p := unsafe.Pointer(&mem[0])
		mem = mem[n:]
		return p
	}
	str := func(s string) *byte {
		p := (*byte)(alloc(wlAligned(len(s) + 1)))
		copy(unsafe.Slice(p, len(s)), s)
		return p
	}
	wl.interfaces = make(map[string]*wlInterface, len(wlSpecs))
	for _, spec := range wlSpecs {
		i := (*wlInterface)(alloc(unsafe.Sizeof(wlInterface{})))
		i.name, i.version = str(spec.name), spec.version
		wl.interfaces[spec.name] = i
	}
	msgs := func(spec []wlMessageSpec) *wlMessage {
		rows := unsafe.Slice((*wlMessage)(alloc(unsafe.Sizeof(wlMessage{})*uintptr(len(spec)))), len(spec))
		for n, row := range spec {
			types := unsafe.Slice((**wlInterface)(alloc(8*uintptr(len(row.types)))), len(row.types))
			for p, name := range row.types {
				types[p] = wl.interfaces[name]
				if name != "" && types[p] == nil {
					panic(fmt.Sprintf("missing interface %s for %s", name, row.name))
				}
			}
			rows[n] = wlMessage{str(row.name), str(row.signature), unsafe.SliceData(types)}
		}
		return unsafe.SliceData(rows)
	}
	for _, spec := range wlSpecs {
		i := wl.interfaces[spec.name]
		i.methodCount, i.eventCount = int32(len(spec.requests)), int32(len(spec.events))
		i.methods, i.events = msgs(spec.requests), msgs(spec.events)
	}
	return nil
}

func wlAligned(n int) uintptr            { return uintptr((n + 7) &^ 7) }
func wlArgs(p *uintptr, n int) []uintptr { return unsafe.Slice(p, n) }

func wlListen(p uintptr, f wlHandler) {
	if p != 0 {
		wlHandlers.Store(p, f)
		wl.addDispatcher(p, wl.callback, 0, 0)
	}
}

func wlForget(p uintptr) {
	if p != 0 {
		wlHandlers.Delete(p)
		wl.destroy(p)
	}
}

func wlDrop(p uintptr, op uint32) {
	if p != 0 {
		wlHandlers.Delete(p)
		wlMarshal(p, op, nil, wl.version(p), 1)
	}
}

func wlMarshal(p uintptr, op uint32, i *wlInterface, version, flags uint32, args ...uintptr) uintptr {
	r, _, _ := purego.SyscallN(wl.marshal, p, uintptr(op), uintptr(unsafe.Pointer(i)), uintptr(version), uintptr(flags), uintptr(unsafe.Pointer(unsafe.SliceData(args))))
	return r
}

func wlRequest(p uintptr, op uint32, args ...uintptr) {
	wlMarshal(p, op, nil, wl.version(p), 0, args...)
}

func wlNew(p uintptr, op uint32, name string, args ...uintptr) uintptr {
	return wlMarshal(p, op, wl.interfaces[name], wl.version(p), 0, args...)
}

func wlBind(registry, name uintptr, iface string, version uint32) uintptr {
	i := wl.interfaces[iface]
	return wlMarshal(registry, wlRegistryBind, i, version, 0, name, uintptr(unsafe.Pointer(i.name)), uintptr(version), 0)
}

// wlCString returns a NUL-terminated heap copy. Requests pass its address as a
// uintptr through several calls, so it must not live on a movable stack.
//
//go:noinline
func wlCString(s string) []byte {
	data := make([]byte, len(s)+1)
	copy(data, s)
	return data
}

func wlRequestString(p uintptr, op uint32, s string) {
	data := wlCString(s)
	wlRequest(p, op, uintptr(unsafe.Pointer(&data[0])))
	runtime.KeepAlive(data)
}

func wlString(arg *uintptr) string { return xString(*(**byte)(unsafe.Pointer(arg))) }

func wlArrayValue(arg *uintptr) *wlArray { return *(**wlArray)(unsafe.Pointer(arg)) }

func wlStates(a *wlArray) []uint32 {
	if a.size > 4096 || a.data == nil {
		return nil
	}
	return unsafe.Slice((*uint32)(a.data), int(a.size)/4)
}

func wlRequestStringObject(p uintptr, op uint32, s string, obj uintptr) {
	data := wlCString(s)
	wlRequest(p, op, uintptr(unsafe.Pointer(&data[0])), obj)
	runtime.KeepAlive(data)
}

func wlSurrounding(p uintptr, s string, cursor, anchor int) {
	data := wlCString(s)
	wlRequest(p, zwpTextInputV3SetSurroundingText, uintptr(unsafe.Pointer(&data[0])), uintptr(cursor), uintptr(anchor))
	runtime.KeepAlive(data)
}
