//go:build linux && !android

package text

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDesktopFontCacheFollowsInputs(t *testing.T) {
	root := t.TempDir()
	for name, dir := range map[string]string{"HOME": "home", "XDG_CONFIG_HOME": "config", "XDG_DATA_HOME": "data", "XDG_CACHE_HOME": "cache"} {
		t.Setenv(name, filepath.Join(root, dir))
	}
	fonts := filepath.Join(root, "data", "fonts", "family")
	for _, dir := range []string{fonts, filepath.Join(root, "config")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	face := filepath.Join(fonts, "Face.ttf")
	write := func(path string) {
		t.Helper()
		// Separate writes far enough for any file system's timestamps.
		time.Sleep(5 * time.Millisecond)
		if err := os.WriteFile(path, []byte(path), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(face)
	cache := filepath.Join(root, "cache", "fego", "desktop-font")
	resolves := 0
	resolve := func() ([2]candidate, [2]bool) {
		resolves++
		return [2]candidate{{face, 3}}, [2]bool{true, false}
	}
	lookup := func(want int, why string) {
		t.Helper()
		fonts, ok := cachedDesktopFont(cache, resolve)
		if fonts[0] != (candidate{face, 3}) || ok != [2]bool{true, false} {
			t.Fatalf("%s: got %v %v", why, fonts, ok)
		}
		if resolves != want {
			t.Fatalf("%s: %d lookups, want %d", why, resolves, want)
		}
	}
	lookup(1, "first start")
	lookup(1, "unchanged inputs")
	if err := os.Mkdir(filepath.Join(fonts, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	lookup(2, "new font directory")
	write(filepath.Join(fonts, "nested", "Other.ttf"))
	lookup(3, "font added below a leaf directory")
	write(filepath.Join(root, "config", "kdeglobals"))
	lookup(4, "desktop settings changed")
	t.Setenv("LANG", "zz_ZZ.UTF-8")
	lookup(5, "locale changed")
	write(face)
	lookup(6, "cached face replaced")
	if err := os.WriteFile(cache, []byte("fego desktop font 1\nbroken"), 0o600); err != nil {
		t.Fatal(err)
	}
	lookup(7, "corrupt cache")
	lookup(7, "rewritten cache")
	t.Setenv("FONTCONFIG_FILE", filepath.Join(root, "fonts.conf"))
	lookup(8, "custom Fontconfig file")
	lookup(9, "custom Fontconfig file is never cached")
}
