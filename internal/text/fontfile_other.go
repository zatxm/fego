//go:build !unix

package text

import (
	"io"
	"os"
)

func openFontFile(path string) (io.ReaderAt, io.Closer, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	return f, f, nil
}
