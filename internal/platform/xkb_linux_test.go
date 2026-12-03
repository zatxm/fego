//go:build linux && !android && (amd64 || arm64)

package platform

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

func TestWaylandXKBLayoutAndCompose(t *testing.T) {
	if err := loadXKB(); err != nil {
		t.Skipf("xkbcommon unavailable: %v", err)
	}
	lib, err := purego.Dlopen("libxkbcommon.so.0", purego.RTLD_LOCAL|purego.RTLD_NOW)
	if err != nil {
		t.Fatal(err)
	}
	defer purego.Dlclose(lib)
	type names struct{ rules, model, layout, variant, options *byte }
	var fromNames func(uintptr, *names, uint32) uintptr
	var asString func(uintptr, uint32) *byte
	purego.RegisterLibFunc(&fromNames, lib, "xkb_keymap_new_from_names")
	purego.RegisterLibFunc(&asString, lib, "xkb_keymap_get_as_string")
	t.Setenv("LC_ALL", "C.UTF-8")
	for _, tc := range []struct{ layout, want string }{{"us", "y"}, {"de", "z"}} {
		t.Run(tc.layout, func(t *testing.T) {
			context := xkb.context(0)
			if context == 0 {
				t.Fatal("create XKB context")
			}
			defer xkb.contextFree(context)
			layout := append([]byte(tc.layout), 0)
			m := fromNames(context, &names{layout: &layout[0]}, 0)
			if m == 0 {
				t.Skipf("keyboard rules for %s are unavailable", tc.layout)
			}
			defer xkb.keymapFree(m)
			raw := asString(m, 1)
			if raw == nil {
				t.Fatal("serialize XKB keymap")
			}
			libc, err := purego.Dlopen("libc.so.6", purego.RTLD_LOCAL|purego.RTLD_NOW)
			if err != nil {
				t.Fatal(err)
			}
			defer purego.Dlclose(libc)
			var free func(*byte)
			purego.RegisterLibFunc(&free, libc, "free")
			keymap := xString(raw) + "\x00"
			free(raw)
			f, err := os.Create(filepath.Join(t.TempDir(), "keymap"))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := f.WriteString(keymap); err != nil {
				t.Fatal(err)
			}
			fd, err := unix.Dup(int(f.Fd()))
			if err != nil {
				t.Fatal(err)
			}
			k := waylandKeys{}
			defer k.close()
			k.setMap(wlKeyboardKeymapFormatXkbV1, fd, len(keymap))
			ev, txt := k.event(21, true, false) // Physical Y position on US ANSI.
			if ev.Key != tc.want || txt != tc.want {
				t.Fatalf("%s layout: %#v, %q", tc.layout, ev, txt)
			}
			// Pointer events read the cached modifiers set by wl_keyboard.modifiers.
			k.setModifiers(1, 0, 0, 0) // Shift depressed.
			if ev, txt = k.event(21, true, false); !ev.Shift || txt != strings.ToUpper(tc.want) {
				t.Fatalf("%s layout with Shift: %#v, %q", tc.layout, ev, txt)
			}
			if !k.modifiers().Shift {
				t.Fatal("pointer modifiers missed Shift")
			}
			k.setModifiers(0, 0, 0, 0)
			if k.modifiers().Shift {
				t.Fatal("pointer modifiers kept a released Shift")
			}
			if tc.layout == "de" && k.compose != 0 {
				_, txt = k.event(13, true, false) // Dead acute in the German layout.
				if txt != "" {
					t.Fatalf("dead key committed %q", txt)
				}
				_, txt = k.event(30, true, false)
				if txt != "á" {
					t.Fatalf("expected acute-accented a, got %q", txt)
				}
			}
		})
	}
}
