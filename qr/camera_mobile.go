//go:build (android || ios) && cgo

package qr

/*
int fe_camera_control(long long id, int action);
*/
import "C"

import (
	"context"
	"unsafe"
)

func capture(s *stream, index int) error {
	control := func(action int) bool { return C.fe_camera_control(C.longlong(s.id), C.int(action)) != 0 }
	if !control(index) {
		return ErrCamera
	}
	defer control(-1)
	for {
		select {
		case <-s.ctx.Done():
			return nil
		case on := <-s.light:
			op := -2
			if on {
				op = -3
			}
			if !control(op) {
				return ErrCamera
			}
		}
	}
}

//export fe_qr_status
func fe_qr_status(id C.longlong, count, flash C.int) {
	if s := current(int64(id)); s != nil {
		switch count {
		case -2:
			s.stop(context.Canceled)
		case -1:
			s.stop(ErrPermission)
		case 0:
			s.stop(ErrCamera)
		default:
			s.info(int(count), flash != 0)
		}
	}
}

//export fe_qr_frame
func fe_qr_frame(id C.longlong, p unsafe.Pointer, length C.longlong, w, h, stride, rotation C.int) {
	if s := current(int64(id)); s != nil && p != nil && length > 0 && length <= 64<<20 {
		s.frame(unsafe.Slice((*byte)(p), int(length)), int(w), int(h), int(stride), 1, int(rotation))
	}
}
