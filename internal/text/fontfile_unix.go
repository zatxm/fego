//go:build unix

package text

import (
	"io"
	"os"
	"syscall"
)

type mappedFont []byte

func (m *mappedFont) Close() error {
	data := *m
	*m = nil
	return syscall.Munmap(data)
}

func (m *mappedFont) released() bool { return *m == nil }

func mapFontFile(f *os.File) ([]byte, io.Closer) {
	info, err := f.Stat()
	// Small faces can fault most of the file into RSS just to render a few
	// labels. Read their tables on demand and keep mappings for large fonts
	// (notably CJK collections) with many scattered outline reads.
	if err != nil || info.Size() <= 2<<20 || info.Size() > 1<<31 || !info.Mode().IsRegular() {
		return nil, nil
	}
	data, err := syscall.Mmap(int(f.Fd()), 0, int(info.Size()), syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		return nil, nil
	}
	m := mappedFont(data)
	return data, &m
}
