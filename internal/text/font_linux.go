//go:build linux && !android

package text

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash"
	"hash/fnv"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// desktopFont is the desktop's sans-serif face for both weights. Asking the
// desktop and Fontconfig takes three processes and tens of milliseconds
// before the first frame, so the answer is cached until any input of those
// lookups changes.
var desktopFont = sync.OnceValues(func() ([2]candidate, [2]bool) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return resolveDesktopFont()
	}
	return cachedDesktopFont(filepath.Join(dir, "fego", "desktop-font"), resolveDesktopFont)
})

func resolveDesktopFont() ([2]candidate, [2]bool) {
	family := "sans-serif"
	desktop := strings.ToLower(os.Getenv("XDG_CURRENT_DESKTOP"))
	switch {
	case strings.Contains(desktop, "kde"):
		for _, program := range []string{"kreadconfig6", "kreadconfig5"} {
			value, err := exec.Command(program, "--file", "kdeglobals", "--group", "General", "--key", "font").Output()
			if name, _, _ := strings.Cut(strings.TrimSpace(string(value)), ","); err == nil && name != "" {
				family = name
				break
			}
		}
	default:
		if value, err := exec.Command("gsettings", "get", "org.gnome.desktop.interface", "font-name").Output(); err == nil {
			name := strings.Trim(strings.TrimSpace(string(value)), "'\"")
			if base := strings.TrimRight(name, "0123456789. "); base != "" {
				family = base
			}
		}
	}
	var fonts [2]candidate
	var ok [2]bool
	var wg sync.WaitGroup
	for weight, style := range []string{"Regular", "Bold"} {
		wg.Go(func() {
			value, err := exec.Command("fc-match", "-f", "%{file}\t%{index}", family+":style="+style).Output()
			file, number, found := strings.Cut(string(value), "\t")
			index, parseErr := strconv.Atoi(number)
			if err == nil && found && file != "" && parseErr == nil && index >= 0 {
				fonts[weight], ok[weight] = candidate{file, index & 0xffff}, true
			}
		})
	}
	wg.Wait()
	return fonts, ok
}

const fontCacheHeader = "fego desktop font 1"

// cachedDesktopFont returns the cached lookup while its inputs are unchanged,
// otherwise resolves and stores it. The cache is only an accelerator.
func cachedDesktopFont(path string, resolve func() ([2]candidate, [2]bool)) ([2]candidate, [2]bool) {
	key, cacheable := fontLookupKey()
	if cacheable {
		if fonts, ok, hit := readFontCache(path, key); hit {
			return fonts, ok
		}
	}
	fonts, ok := resolve()
	// Fontconfig may refresh its caches while resolving; key the result by
	// the state it was resolved in.
	if key, cacheable = fontLookupKey(); cacheable {
		writeFontCache(path, key, fonts, ok)
	}
	return fonts, ok
}

func readFontCache(path, key string) (fonts [2]candidate, ok [2]bool, hit bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return fonts, ok, false
	}
	lines := strings.Split(string(data), "\n")
	if len(lines) != 5 || lines[0] != fontCacheHeader || lines[1] != key || lines[4] != "" {
		return fonts, ok, false
	}
	for weight, line := range lines[2:4] {
		if line == "-" {
			continue
		}
		stamp, rest, found := strings.Cut(line, "\t")
		number, file, found2 := strings.Cut(rest, "\t")
		index, err := strconv.Atoi(number)
		if !found || !found2 || err != nil || index < 0 || file == "" || fileStamp(file) != stamp {
			return fonts, ok, false
		}
		fonts[weight], ok[weight] = candidate{file, index}, true
	}
	return fonts, ok, true
}

func writeFontCache(path, key string, fonts [2]candidate, ok [2]bool) {
	var b strings.Builder
	b.WriteString(fontCacheHeader + "\n" + key + "\n")
	for weight := range fonts {
		f := fonts[weight]
		if !ok[weight] {
			b.WriteString("-\n")
			continue
		}
		if strings.ContainsAny(f.path, "\n\t") {
			return
		}
		fmt.Fprintf(&b, "%s\t%d\t%s\n", fileStamp(f.path), f.index, f.path)
	}
	dir := filepath.Dir(path)
	if os.MkdirAll(dir, 0o700) != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".desktop-font-*")
	if err != nil {
		return
	}
	_, err = tmp.WriteString(b.String())
	if closeErr := tmp.Close(); err != nil || closeErr != nil || os.Rename(tmp.Name(), path) != nil {
		os.Remove(tmp.Name())
	}
}

// fileStamp identifies a file version; a missing file has its own stamp.
func fileStamp(path string) string {
	var st syscall.Stat_t
	return string(appendStamp(nil, path, &st))
}

func appendStamp(b []byte, path string, st *syscall.Stat_t) []byte {
	if syscall.Stat(path, st) != nil {
		*st = syscall.Stat_t{}
		return append(b, "missing"...)
	}
	b = strconv.AppendInt(b, int64(st.Mtim.Sec), 36)
	b = append(b, '.')
	b = strconv.AppendInt(b, int64(st.Mtim.Nsec), 36)
	b = append(b, '.')
	b = strconv.AppendInt(b, st.Size, 36)
	b = append(b, '.')
	return strconv.AppendUint(b, uint64(st.Mode), 36)
}

// lookupKey hashes path stamps without per-entry allocations: validating
// the cache must stay far cheaper than the lookup it replaces.
type lookupKey struct {
	h    hash.Hash
	buf  []byte
	dirs []byte
	st   syscall.Stat_t
}

func (k *lookupKey) stamp(path string) {
	k.buf = append(k.buf[:0], path...)
	k.buf = append(k.buf, ' ')
	k.buf = appendStamp(k.buf, path, &k.st)
	k.h.Write(append(k.buf, '\n'))
}

// entries calls fn with the name and dirent type of each entry of dir.
func (k *lookupKey) entries(dir string, fn func(name []byte, kind byte)) {
	fd, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return
	}
	defer syscall.Close(fd)
	if k.dirs == nil {
		k.dirs = make([]byte, 16<<10)
	}
	for {
		n, err := syscall.Getdents(fd, k.dirs)
		if err != nil || n <= 0 {
			return
		}
		// linux_dirent64: inode, offset, record length, type, name.
		for at := 0; at+19 < n; {
			size := int(binary.NativeEndian.Uint16(k.dirs[at+16:]))
			if size == 0 || at+size > n {
				return
			}
			name := k.dirs[at+19 : at+size]
			if i := bytes.IndexByte(name, 0); i >= 0 {
				name = name[:i]
			}
			if string(name) != "." && string(name) != ".." {
				fn(name, k.dirs[at+18])
			}
			at += size
		}
	}
}

// listing stamps a directory and its entries, following links into conf.avail.
func (k *lookupKey) listing(dir string) {
	k.stamp(dir)
	var names []string
	k.entries(dir, func(name []byte, _ byte) { names = append(names, string(name)) })
	slices.Sort(names)
	for _, name := range names {
		k.stamp(dir + "/" + name)
	}
}

// tree stamps a directory and every directory below it. Adding or removing a
// font changes the mtime of the directory holding it.
func (k *lookupKey) tree(dir string, depth int) {
	k.stamp(dir)
	// A directory's link count is 2 plus its subdirectories on most file
	// systems; then a leaf need not be listed. Others report 1.
	if depth >= 8 || k.st.Mode&syscall.S_IFMT != syscall.S_IFDIR || uint64(k.st.Nlink) == 2 {
		return
	}
	var subdirs []string
	k.entries(dir, func(name []byte, kind byte) {
		const typeDir, typeLink, typeUnknown = 4, 10, 0
		if kind == typeDir || kind == typeLink || kind == typeUnknown {
			subdirs = append(subdirs, string(name))
		}
	})
	slices.Sort(subdirs)
	for _, name := range subdirs {
		k.tree(dir+"/"+name, depth+1)
	}
}

// fontLookupKey digests everything the desktop font lookup reads: its
// environment, the GSettings/dconf and KDE settings files, the Fontconfig
// configuration, font directories and Fontconfig's own caches.
func fontLookupKey() (string, bool) {
	for _, name := range []string{"FONTCONFIG_FILE", "FONTCONFIG_PATH", "FONTCONFIG_SYSROOT", "GSETTINGS_SCHEMA_DIR"} {
		if os.Getenv(name) != "" {
			return "", false // Unusual configuration: always ask.
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", false
	}
	k := &lookupKey{h: fnv.New128a()}
	for _, name := range []string{"XDG_CURRENT_DESKTOP", "PATH", "LANG", "LANGUAGE", "LC_ALL", "LC_CTYPE", "LC_MESSAGES", "FC_LANG",
		"XDG_CONFIG_HOME", "XDG_CONFIG_DIRS", "XDG_DATA_HOME", "XDG_DATA_DIRS", "XDG_CACHE_HOME", "DCONF_PROFILE", "GSETTINGS_BACKEND"} {
		k.h.Write(strconv.AppendQuote(append([]byte(name), '='), os.Getenv(name)))
	}
	xdg := func(name, fallback string) string {
		if v := os.Getenv(name); filepath.IsAbs(v) {
			return v
		}
		return filepath.Join(home, fallback)
	}
	xdgDirs := func(name, fallback string) []string {
		v := os.Getenv(name)
		if v == "" {
			v = fallback
		}
		return filepath.SplitList(v)
	}
	config, data, cache := xdg("XDG_CONFIG_HOME", ".config"), xdg("XDG_DATA_HOME", ".local/share"), xdg("XDG_CACHE_HOME", ".cache")
	configDirs, dataDirs := xdgDirs("XDG_CONFIG_DIRS", "/etc/xdg"), xdgDirs("XDG_DATA_DIRS", "/usr/local/share:/usr/share")
	profile := os.Getenv("DCONF_PROFILE")
	if profile == "" {
		profile = "user"
	}
	k.stamp(filepath.Join(config, "dconf", "user"))
	k.stamp(filepath.Join("/etc/dconf/profile", profile))
	k.listing("/etc/dconf/db")
	for _, dir := range append([]string{data}, dataDirs...) {
		k.stamp(filepath.Join(dir, "glib-2.0", "schemas", "gschemas.compiled"))
		k.stamp(filepath.Join(dir, "dconf", "profile", profile))
	}
	for _, dir := range append([]string{config}, configDirs...) {
		k.stamp(filepath.Join(dir, "kdeglobals"))
	}
	k.listing("/etc/fonts")
	k.listing("/etc/fonts/conf.d")
	k.listing(filepath.Join(config, "fontconfig"))
	k.listing(filepath.Join(config, "fontconfig", "conf.d"))
	k.stamp(filepath.Join(home, ".fonts.conf"))
	k.listing(filepath.Join(home, ".fonts.conf.d"))
	for _, dir := range []string{"/usr/share/fonts", "/usr/local/share/fonts", filepath.Join(data, "fonts"), filepath.Join(home, ".fonts")} {
		k.tree(dir, 0)
	}
	// Fontconfig rewrites these after fonts are installed anywhere it scans.
	k.stamp("/var/cache/fontconfig")
	k.stamp(filepath.Join(cache, "fontconfig"))
	return hex.EncodeToString(k.h.Sum(nil)), true
}

func init() {
	systemLatin = func(s *System, bold bool) *source {
		fonts, ok := desktopFont()
		weight := 0
		if bold {
			weight = 1
			// sfnt cannot select a named instance of a variable font.
			// Keep the existing bold face if Fontconfig resolves both
			// weights to the same underlying face.
			if fonts[0] == fonts[1] {
				return nil
			}
		}
		if !ok[weight] {
			return nil
		}
		return s.openCandidates(fonts[weight : weight+1])
	}
}
