//go:build !unix

package text

import (
	"io"
	"os"
)

func mapFontFile(*os.File) ([]byte, io.Closer) { return nil, nil }
