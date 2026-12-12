//go:build unix

package text

import (
	"bytes"
	"io"
	"os"
	"syscall"
)

// mappedFont is a read-only view of a font file. Reading glyph outlines and
// tables copies from shared page-cache memory instead of issuing a read
// system call each time.
type mappedFont struct {
	*bytes.Reader
	data []byte
}

// Close unmaps the file. Reads after Close see an empty file, not freed memory.
func (m *mappedFont) Close() error {
	data := m.data
	m.data, m.Reader = nil, bytes.NewReader(nil)
	return syscall.Munmap(data)
}

func (m *mappedFont) released() bool { return m.data == nil }

// openFontFile keeps the io.ReaderAt semantics sfnt applies to files, so
// font selection and parsing match reading the file directly.
func openFontFile(path string) (io.ReaderAt, io.Closer, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	// Small faces can fault most of the file into RSS just to render a few
	// labels. Read their tables on demand and keep mappings for large fonts
	// (notably CJK collections) with many scattered outline reads.
	if err != nil || info.Size() <= 2<<20 || info.Size() > 1<<31 || !info.Mode().IsRegular() {
		return f, f, nil
	}
	data, err := syscall.Mmap(int(f.Fd()), 0, int(info.Size()), syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		return f, f, nil
	}
	f.Close()
	m := &mappedFont{bytes.NewReader(data), data}
	return m, m, nil
}
