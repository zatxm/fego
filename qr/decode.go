// Package qr reads a single QR code from an image, a desktop screen or a camera.
// Decoded text is untrusted. Fego never opens links or stores the payload.
package qr

import (
	"bytes"
	"errors"
	"image"
	"image/draw"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"

	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/qrcode"
)

var (
	ErrNotFound    = errors.New("qr: no readable QR code")
	ErrImage       = errors.New("qr: invalid or oversized image")
	ErrUnsupported = errors.New("qr: capture not supported")
	ErrPermission  = errors.New("qr: camera or screen capture permission denied")
	ErrCamera      = errors.New("qr: camera unavailable")
	ErrBusy        = errors.New("qr: camera already in use")
)

func validSize(w, h int) bool {
	return w > 0 && h > 0 && w <= 16384 && h <= 16384 && w*h <= 16<<20
}

// Decode reads PNG and JPEG data (up to 32 MiB, 16 megapixels).
func Decode(data []byte) (string, error) {
	if len(data) > 32<<20 {
		return "", ErrImage
	}
	r := bytes.NewReader(data)
	cfg, format, err := image.DecodeConfig(r)
	if err != nil || (format != "png" && format != "jpeg") || !validSize(cfg.Width, cfg.Height) {
		return "", ErrImage
	}
	r.Reset(data)
	img, _, err := image.Decode(r)
	if err != nil {
		return "", ErrImage
	}
	return DecodeImage(img)
}

// DecodeImage reads an in-memory image. It does not retain or modify the image.
func DecodeImage(img image.Image) (string, error) {
	if img == nil {
		return "", ErrImage
	}
	b := img.Bounds()
	if !validSize(b.Dx(), b.Dy()) {
		return "", ErrImage
	}
	gray, ok := img.(*image.Gray)
	if !ok || gray.Stride != b.Dx() {
		gray = image.NewGray(image.Rect(0, 0, b.Dx(), b.Dy()))
		draw.Draw(gray, gray.Rect, image.White, image.Point{}, draw.Src)
		draw.Draw(gray, gray.Rect, img, b.Min, draw.Over)
	}
	return decodeGray(gray.Pix, b.Dx(), b.Dy())
}

func decodeGray(p []byte, w, h int) (string, error) {
	if w < 21 || h < 21 || len(p) < w*h {
		return "", ErrNotFound
	}
	source, err := gozxing.NewPlanarYUVLuminanceSource(p[:w*h], w, h, 0, 0, w, h, false)
	if err != nil {
		return "", ErrImage
	}
	bitmap, err := gozxing.NewBinaryBitmap(gozxing.NewHybridBinarizer(source))
	if err != nil {
		return "", ErrImage
	}
	reader := qrcode.NewQRCodeReader()
	hints := map[gozxing.DecodeHintType]any{gozxing.DecodeHintType_TRY_HARDER: true}
	if result, err := reader.Decode(bitmap, hints); err == nil {
		return result.GetText(), nil
	}
	// Invert only the decoder's bit matrix. A second luminance image would
	// allocate a full frame on every miss and may contain private screen data.
	if matrix, err := bitmap.GetBlackMatrix(); err == nil {
		matrix.FlipAll()
		if result, err := reader.Decode(bitmap, hints); err == nil {
			return result.GetText(), nil
		}
	}
	return "", ErrNotFound
}

// DecodeFile reads a single local PNG or JPEG chosen by the user.
func DecodeFile(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 32<<20 {
		return "", ErrImage
	}
	f, err := os.Open(path)
	if err != nil {
		return "", ErrImage
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil || !stat.Mode().IsRegular() {
		return "", ErrImage
	}
	data, err := io.ReadAll(io.LimitReader(f, 32<<20+1))
	if err != nil {
		return "", ErrImage
	}
	return Decode(data)
}
