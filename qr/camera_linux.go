//go:build linux && !android && (amd64 || arm64)

package qr

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Single-plane capture ABI from linux/videodev2.h (64-bit). The stream owns
// its memory mappings until STREAMOFF, even when decoding succeeds mid-frame.
const (
	queryCap      = 0x80685600
	setFormat     = 0xc0d05605
	reqBuffers    = 0xc0145608
	queryBuffer   = 0xc0585609
	queueBuffer   = 0xc058560f
	dequeueBuffer = 0xc0585611
	streamOn      = 0x40045612
	streamOff     = 0x40045613
	yuyv          = 0x56595559
	nv12          = 0x3231564e
	mjpg          = 0x47504a4d
)

func ioctl(fd int, request uintptr, data unsafe.Pointer) error {
	for {
		_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), request, uintptr(data))
		if errno == 0 {
			return nil
		}
		if errno != unix.EINTR {
			return errno
		}
	}
}

func capture(s *stream, index int) error {
	paths, _ := filepath.Glob("/dev/video[0-9]*")
	var devices []string
	missing := ErrCamera
	for _, path := range paths {
		fd, err := unix.Open(path, unix.O_RDWR|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
		if err != nil {
			if errors.Is(err, unix.EACCES) {
				missing = ErrPermission
			}
			continue
		}
		var cap [26]uint32
		err = ioctl(fd, queryCap, unsafe.Pointer(&cap))
		unix.Close(fd)
		if err != nil {
			continue
		}
		flags := cap[21]
		if flags&0x80000000 != 0 {
			flags = cap[22]
		}
		if flags&1 != 0 && flags&0x4000000 != 0 {
			devices = append(devices, path)
		}
	}
	if len(devices) == 0 {
		return missing
	}
	fd, err := unix.Open(devices[index%len(devices)], unix.O_RDWR|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	s.info(len(devices), false)
	var format [52]uint32
	for _, kind := range []uint32{yuyv, nv12, mjpg} {
		format = [52]uint32{1, 0, 640, 480, kind, 0}
		if ioctl(fd, setFormat, unsafe.Pointer(&format)) == nil && (format[4] == yuyv || format[4] == nv12 || format[4] == mjpg) {
			break
		}
		format[4] = 0
	}
	w, h, stride := int(format[2]), int(format[3]), int(format[6])
	if format[4] == 0 || !validSize(w, h) {
		return ErrCamera
	}
	req := [5]uint32{3, 1, 1}
	if err = ioctl(fd, reqBuffers, unsafe.Pointer(&req)); err != nil {
		return err
	}
	if req[0] == 0 || req[0] > 32 {
		return ErrCamera
	}
	bufs := make([][]byte, req[0])
	for i := range bufs {
		b := [22]uint32{0: uint32(i), 1: 1, 15: 1}
		if err = ioctl(fd, queryBuffer, unsafe.Pointer(&b)); err != nil {
			return err
		}
		if b[18] == 0 || b[18] > 64<<20 {
			return ErrCamera
		}
		buf, err := unix.Mmap(fd, int64(b[16]), int(b[18]), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
		if err != nil {
			return err
		}
		defer unix.Munmap(buf)
		bufs[i] = buf
		if err = ioctl(fd, queueBuffer, unsafe.Pointer(&b)); err != nil {
			return err
		}
	}
	if err = unix.IoctlSetPointerInt(fd, streamOn, 1); err != nil {
		return err
	}
	defer unix.IoctlSetPointerInt(fd, streamOff, 1)
	polls := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	last := time.Now()
	var next time.Time
	for s.ctx.Err() == nil {
		n, err := unix.Poll(polls, 100)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return err
		}
		if time.Since(last) > 5*time.Second {
			return ErrCamera
		}
		if n == 0 {
			continue
		}
		if polls[0].Revents&unix.POLLIN == 0 {
			return ErrCamera
		}
		b := [22]uint32{1: 1, 15: 1}
		err = ioctl(fd, dequeueBuffer, unsafe.Pointer(&b))
		if err == unix.EAGAIN {
			continue
		}
		if err != nil {
			return err
		}
		if int(b[0]) >= len(bufs) || int(b[2]) > len(bufs[b[0]]) {
			return ErrCamera
		}
		if time.Now().After(next) && b[3]&0x40 == 0 {
			data := bufs[b[0]][:b[2]]
			switch format[4] {
			case mjpg:
				if cfg, e := jpeg.DecodeConfig(bytes.NewReader(data)); e == nil && cfg.Width == w && cfg.Height == h {
					if img, e := jpeg.Decode(bytes.NewReader(data)); e == nil {
						switch plane := img.(type) {
						case *image.YCbCr:
							s.frame(plane.Y, w, h, plane.YStride, 1, 0)
						case *image.Gray:
							s.frame(plane.Pix, w, h, plane.Stride, 1, 0)
						}
					}
				}
			case yuyv:
				s.frame(data, w, h, stride, 2, 0)
			case nv12:
				s.frame(data, w, h, stride, 1, 0)
			}
			next = time.Now().Add(100 * time.Millisecond)
			if !s.last.IsZero() {
				last = s.last
			}
		}
		if err = ioctl(fd, queueBuffer, unsafe.Pointer(&b)); err != nil {
			return err
		}
	}
	return nil
}
