//go:build linux && !android && (amd64 || arm64)

package platform

import (
	"errors"
	"image"
	"os"
	"unsafe"

	"github.com/ebitengine/purego"
)

// X11Screen copies the root window on a dedicated connection. Never capture an
// XWayland root window: only the compositor can present the full desktop.
func X11Screen() (*image.Gray, error) {
	if err := loadX11(); err != nil {
		return nil, err
	}
	lib, err := purego.Dlopen("libX11.so.6", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, err
	}
	defer purego.Dlclose(lib)
	var width, height func(uintptr, int32) int32
	var get func(uintptr, uintptr, int32, int32, uint32, uint32, uintptr, int32) *xImage
	purego.RegisterLibFunc(&width, lib, "XDisplayWidth")
	purego.RegisterLibFunc(&height, lib, "XDisplayHeight")
	purego.RegisterLibFunc(&get, lib, "XGetImage")
	d := xl.openDisplay(os.Getenv("DISPLAY"))
	if d == 0 {
		return nil, errors.New("fego: cannot open X11 display")
	}
	defer xl.closeDisplay(d)
	screen := xl.defaultScreen(d)
	w, h := int(width(d, screen)), int(height(d, screen))
	if w <= 0 || h <= 0 || w*h > 16<<20 {
		return nil, errors.New("fego: unsupported display size")
	}
	img := get(d, xl.rootWindow(d, screen), 0, 0, uint32(w), uint32(h), ^uintptr(0), 2)
	if img == nil {
		return nil, errors.New("fego: cannot capture X11 screen")
	}
	defer xl.destroyImage(img)
	if img.Data == nil || img.BitsPerPixel != 32 || img.Depth != 24 || int(img.BytesPerLine) < 4*w || img.ByteOrder != 0 {
		return nil, errors.New("fego: unsupported display format")
	}
	dst := image.NewGray(image.Rect(0, 0, w, h))
	pixels := unsafe.Slice(img.Data, int(img.BytesPerLine)*h)
	for y := range h {
		row := pixels[y*int(img.BytesPerLine):]
		for x := range w {
			dst.Pix[y*w+x] = byte((int(row[x*4]) + int(row[x*4+1])*2 + int(row[x*4+2])) / 4)
		}
	}
	return dst, nil
}
