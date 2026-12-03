//go:build linux && !android && (amd64 || arm64)

package platform

import (
	"os"
	"sync"
	"unicode"
	"unsafe"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

var xkb struct {
	context     func(int32) uintptr
	contextFree func(uintptr)
	keymap      func(uintptr, *byte, uint32, uint32) uintptr
	keymapFree  func(uintptr)
	state       func(uintptr) uintptr
	stateFree   func(uintptr)
	mask        func(uintptr, uint32, uint32, uint32, uint32, uint32, uint32) uint32
	mod         func(uintptr, string, uint32) int32
	sym         func(uintptr, uint32) uint32
	layout      func(uintptr, uint32) uint32
	level       func(uintptr, uint32, uint32, uint32, **uint32) int32
	toRune      func(uint32) uint32
	repeats     func(uintptr, uint32) int32
	table       func(uintptr, string, uint32) uintptr
	tableFree   func(uintptr)
	compose     func(uintptr, uint32) uintptr
	composeFree func(uintptr)
	feed        func(uintptr, uint32) uint32
	status      func(uintptr) uint32
	composed    func(uintptr) uint32
	reset       func(uintptr)
}

var loadXKB = sync.OnceValue(func() error {
	h, err := purego.Dlopen("libxkbcommon.so.0", purego.RTLD_LOCAL|purego.RTLD_NOW)
	if err != nil {
		return err
	}
	for _, s := range []struct {
		name string
		fn   any
	}{
		{"context_new", &xkb.context}, {"context_unref", &xkb.contextFree},
		{"keymap_new_from_string", &xkb.keymap}, {"keymap_unref", &xkb.keymapFree},
		{"state_new", &xkb.state}, {"state_unref", &xkb.stateFree},
		{"state_update_mask", &xkb.mask}, {"state_mod_name_is_active", &xkb.mod},
		{"state_key_get_one_sym", &xkb.sym}, {"state_key_get_layout", &xkb.layout},
		{"keymap_key_get_syms_by_level", &xkb.level}, {"keysym_to_utf32", &xkb.toRune},
		{"keymap_key_repeats", &xkb.repeats},
		{"compose_table_new_from_locale", &xkb.table}, {"compose_table_unref", &xkb.tableFree},
		{"compose_state_new", &xkb.compose}, {"compose_state_unref", &xkb.composeFree},
		{"compose_state_feed", &xkb.feed}, {"compose_state_get_status", &xkb.status},
		{"compose_state_get_one_sym", &xkb.composed}, {"compose_state_reset", &xkb.reset},
	} {
		p, e := purego.Dlsym(h, "xkb_"+s.name)
		if e != nil {
			return e
		}
		purego.RegisterFunc(s.fn, p)
	}
	return nil
})

type waylandKeys struct {
	context, keymap, state, compose uintptr
	// mods caches the effective modifiers; pointer events read them per motion.
	mods Event
}

func (k *waylandKeys) setMap(format uint32, fd, size int) {
	defer unix.Close(fd)
	if format != wlKeyboardKeymapFormatXkbV1 || size < 1 || size > 8<<20 {
		return
	}
	data, err := unix.Mmap(fd, 0, size, unix.PROT_READ, unix.MAP_PRIVATE)
	if err != nil {
		return
	}
	defer unix.Munmap(data)
	if data[size-1] != 0 {
		return
	}
	if k.context == 0 {
		k.context = xkb.context(0)
		if k.context == 0 {
			return
		}
		locale := "C"
		for _, key := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
			if v := os.Getenv(key); v != "" {
				locale = v
				break
			}
		}
		if table := xkb.table(k.context, locale, 0); table != 0 {
			k.compose = xkb.compose(table, 0)
			xkb.tableFree(table)
		}
	}
	m := xkb.keymap(k.context, unsafe.SliceData(data), 1, 0)
	if m == 0 {
		return
	}
	s := xkb.state(m)
	if s == 0 {
		xkb.keymapFree(m)
		return
	}
	k.clearMap()
	k.keymap, k.state = m, s
	k.refreshModifiers()
}

// setModifiers applies a wl_keyboard.modifiers event.
func (k *waylandKeys) setModifiers(depressed, latched, locked, group uint32) {
	if k.state == 0 {
		return
	}
	xkb.mask(k.state, depressed, latched, locked, 0, 0, group)
	k.refreshModifiers()
}

func (k *waylandKeys) refreshModifiers() {
	const effective = 1 << 3
	k.mods = Event{Shift: xkb.mod(k.state, "Shift", effective) > 0, Control: xkb.mod(k.state, "Control", effective) > 0,
		Alt: xkb.mod(k.state, "Mod1", effective) > 0, Super: xkb.mod(k.state, "Mod4", effective) > 0}
}

func (k *waylandKeys) clearMap() {
	if k.state != 0 {
		xkb.stateFree(k.state)
	}
	if k.keymap != 0 {
		xkb.keymapFree(k.keymap)
	}
	k.state, k.keymap, k.mods = 0, 0, Event{}
	if k.compose != 0 {
		xkb.reset(k.compose)
	}
}

func (k *waylandKeys) close() {
	k.clearMap()
	if k.compose != 0 {
		xkb.composeFree(k.compose)
	}
	if k.context != 0 {
		xkb.contextFree(k.context)
	}
	*k = waylandKeys{}
}

func (k *waylandKeys) modifiers() Event { return k.mods }

func (k *waylandKeys) event(key uint32, down, auto bool) (Event, string) {
	ev := k.modifiers()
	ev.Kind = KeyUp
	if down {
		ev.Kind = KeyDown
	}
	if k.state == 0 {
		return ev, ""
	}
	code := key + 8
	sym := xkb.sym(k.state, code)
	base := sym
	var syms *uint32
	if xkb.level(k.keymap, code, xkb.layout(k.state, code), 0, &syms) > 0 && syms != nil {
		base = *syms
	}
	ev.Key = xKeyName(uintptr(base))
	if ev.Key == "" {
		ev.Key = xKeyName(uintptr(sym))
	}
	if ev.Key == "" {
		if r := rune(xkb.toRune(base)); unicode.IsPrint(r) {
			ev.Key = string(unicode.ToLower(r))
		}
	}
	if !down || ev.Control || ev.Alt || ev.Super {
		return ev, ""
	}
	if k.compose != 0 && !auto {
		xkb.feed(k.compose, sym)
		switch xkb.status(k.compose) {
		case 1:
			return ev, "" // composing
		case 2:
			sym = xkb.composed(k.compose)
			xkb.reset(k.compose)
		case 3:
			xkb.reset(k.compose)
			return ev, ""
		}
	}
	r := rune(xkb.toRune(sym))
	if unicode.IsPrint(r) {
		return ev, string(r)
	}
	return ev, ""
}
