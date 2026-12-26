package qr

import (
	"context"
	"image"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32 = windows.NewLazySystemDLL("user32.dll")
	gdi32  = windows.NewLazySystemDLL("gdi32.dll")
)

// ScanScreen scans the virtual desktop without writing a screenshot to disk.
// Call only in response to a user gesture.
func ScanScreen(ctx context.Context) (string, error) {
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	metric := func(id uintptr) int { v, _, _ := user32.NewProc("GetSystemMetrics").Call(id); return int(int32(v)) }
	x, y, w, h := metric(76), metric(77), metric(78), metric(79)
	if !validSize(w, h) {
		return "", ErrImage
	}
	dc, _, _ := user32.NewProc("GetDC").Call(0)
	if dc == 0 {
		return "", ErrPermission
	}
	defer user32.NewProc("ReleaseDC").Call(0, dc)
	mem, _, _ := gdi32.NewProc("CreateCompatibleDC").Call(dc)
	if mem == 0 {
		return "", ErrImage
	}
	defer gdi32.NewProc("DeleteDC").Call(mem)
	// 32-bit top-down BI_RGB DIB.
	info := [10]uint32{40, uint32(w), uint32(-h), 1 | 32<<16}
	var data *byte
	bitmap, _, _ := gdi32.NewProc("CreateDIBSection").Call(dc, uintptr(unsafe.Pointer(&info)), 0, uintptr(unsafe.Pointer(&data)), 0, 0)
	if bitmap == 0 {
		return "", ErrImage
	}
	defer gdi32.NewProc("DeleteObject").Call(bitmap)
	selectObj := gdi32.NewProc("SelectObject")
	prev, _, _ := selectObj.Call(mem, bitmap)
	if prev == 0 {
		return "", ErrImage
	}
	defer selectObj.Call(mem, prev)
	ok, _, _ := gdi32.NewProc("BitBlt").Call(mem, 0, 0, uintptr(w), uintptr(h), dc, uintptr(x), uintptr(y), 0x40cc0020)
	if ok == 0 || data == nil {
		return "", ErrPermission
	}
	gdi32.NewProc("GdiFlush").Call()
	gray := image.NewGray(image.Rect(0, 0, w, h))
	pixels := unsafe.Slice(data, w*h*4)
	for i := range gray.Pix {
		gray.Pix[i] = byte((int(pixels[4*i]) + 2*int(pixels[4*i+1]) + int(pixels[4*i+2])) / 4)
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return DecodeImage(gray)
}
