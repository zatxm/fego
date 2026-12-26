package qr

import (
	"context"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Media Foundation runs on a COM MTA worker. No camera library is loaded
// before a user opens the scanner (including on Windows N).
type mfObject struct{ table *[44]uintptr }

//go:uintptrescapes
func (o *mfObject) invoke(slot int, args ...uintptr) error {
	hr, _, _ := syscall.SyscallN(o.table[slot], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	return mfError(hr)
}
func (o *mfObject) release() { o.invoke(2) }
func mfError(hr uintptr) error {
	if uint32(hr) == 0x80070005 {
		return ErrPermission
	}
	if int32(hr) < 0 {
		return syscall.Errno(uint32(hr))
	}
	return nil
}

var (
	mfPlatform = windows.NewLazySystemDLL("mfplat.dll")
	mfCapture  = windows.NewLazySystemDLL("mf.dll")
	mfReader   = windows.NewLazySystemDLL("mfreadwrite.dll")
)

//go:uintptrescapes
func mfCall(lib *windows.LazyDLL, method string, args ...uintptr) error {
	p := lib.NewProc(method)
	if p.Find() != nil {
		return ErrUnsupported
	}
	hr, _, _ := p.Call(args...)
	return mfError(hr)
}

func (o *mfObject) setGUID(key, value string) error {
	k, e := windows.GUIDFromString(key)
	if e != nil {
		return e
	}
	v, e := windows.GUIDFromString(value)
	if e != nil {
		return e
	}
	return o.invoke(24, uintptr(unsafe.Pointer(&k)), uintptr(unsafe.Pointer(&v)))
}

func initCOM() error {
	err := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED)
	if err == syscall.Errno(1) {
		return nil
	} // S_FALSE still requires CoUninitialize.
	return err
}

func capture(s *stream, index int) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := initCOM(); err != nil {
		return err
	}
	defer windows.CoUninitialize()
	if err := mfCall(mfPlatform, "MFStartup", 0x20070, 0); err != nil {
		return err
	}
	defer mfCall(mfPlatform, "MFShutdown")
	var attrs *mfObject
	if err := mfCall(mfPlatform, "MFCreateAttributes", uintptr(unsafe.Pointer(&attrs)), 2); err != nil {
		return err
	}
	defer attrs.release()
	// MF_DEVSOURCE_ATTRIBUTE_SOURCE_TYPE = VIDCAP_GUID.
	if err := attrs.setGUID("{c60ac5fe-252a-478f-a0ef-bc8fa5f7cad3}", "{8ac3587a-4ae7-42d8-99e0-0a6013eef90f}"); err != nil {
		return err
	}
	var first **mfObject
	var count uint32
	if err := mfCall(mfCapture, "MFEnumDeviceSources", uintptr(unsafe.Pointer(attrs)), uintptr(unsafe.Pointer(&first)), uintptr(unsafe.Pointer(&count))); err != nil {
		return err
	}
	defer windows.CoTaskMemFree(unsafe.Pointer(first))
	if count == 0 {
		return ErrCamera
	}
	devices := unsafe.Slice(first, count)
	for _, device := range devices {
		defer device.release()
	}
	s.info(len(devices), false)
	device := devices[index%len(devices)]
	iid, _ := windows.GUIDFromString("{279a808d-aec7-40c8-9c6b-a6b492c78a66}")
	var source *mfObject
	if err := device.invoke(33, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&source))); err != nil {
		return err
	}
	defer source.release()
	defer device.invoke(34) // IMFActivate::ShutdownObject
	// Let the reader use Windows video processing to produce uncompressed NV12.
	processing, _ := windows.GUIDFromString("{0f81da2c-b537-4672-a8b2-a681b17307a3}")
	if err := attrs.invoke(21, uintptr(unsafe.Pointer(&processing)), 1); err != nil {
		return err
	}
	var reader *mfObject
	if err := mfCall(mfReader, "MFCreateSourceReaderFromMediaSource", uintptr(unsafe.Pointer(source)), uintptr(unsafe.Pointer(attrs)), uintptr(unsafe.Pointer(&reader))); err != nil {
		return err
	}
	defer reader.release()
	const video = 0xfffffffc
	var media *mfObject
	if err := mfCall(mfPlatform, "MFCreateMediaType", uintptr(unsafe.Pointer(&media))); err != nil {
		return err
	}
	defer media.release()
	if err := media.setGUID("{48eba18e-f8c9-4687-bf11-0a74c9f96a8f}", "{73646976-0000-0010-8000-00aa00389b71}"); err != nil {
		return err
	}
	if err := media.setGUID("{f7e34c9a-42e8-4714-b74b-cb29d72c35e5}", "{3231564e-0000-0010-8000-00aa00389b71}"); err != nil {
		return err
	}
	if err := reader.invoke(7, video, 0, uintptr(unsafe.Pointer(media))); err != nil {
		return err
	}
	var actual *mfObject
	if err := reader.invoke(6, video, uintptr(unsafe.Pointer(&actual))); err != nil {
		return err
	}
	defer actual.release()
	sizeKey, _ := windows.GUIDFromString("{1652c33d-d6b2-4012-b834-72030849a37d}")
	var size uint64
	if err := actual.invoke(8, uintptr(unsafe.Pointer(&sizeKey)), uintptr(unsafe.Pointer(&size))); err != nil {
		return err
	}
	w, h := int(size>>32), int(uint32(size))
	strideKey, _ := windows.GUIDFromString("{644b4e48-1e02-4516-b0eb-c01ca9d49ac6}")
	stride := uint32(w)
	if actual.invoke(7, uintptr(unsafe.Pointer(&strideKey)), uintptr(unsafe.Pointer(&stride))) != nil {
		stride = uint32(w)
	}
	if !validSize(w, h) || int(stride) < w {
		return ErrCamera
	}
	// A synchronous ReadSample may block when the camera stops producing data.
	stopped := make(chan struct{})
	stop := context.AfterFunc(s.ctx, func() {
		defer close(stopped)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if initCOM() == nil {
			defer windows.CoUninitialize()
			source.invoke(12)
		}
	})
	defer func() {
		if !stop() {
			<-stopped
		}
	}()
	for s.ctx.Err() == nil {
		var sample *mfObject
		var flags uint32
		err := reader.invoke(9, video, 0, 0, uintptr(unsafe.Pointer(&flags)), 0, uintptr(unsafe.Pointer(&sample)))
		if err != nil {
			return err
		}
		if flags&0x23 != 0 {
			if sample != nil {
				sample.release()
			}
			return ErrCamera
		}
		if sample == nil {
			continue
		}
		err = readSample(s, sample, w, h, int(stride))
		sample.release()
		if err != nil {
			return err
		}
	}
	return nil
}

func readSample(s *stream, sample *mfObject, w, h, stride int) error {
	var buf *mfObject
	if err := sample.invoke(41, uintptr(unsafe.Pointer(&buf))); err != nil {
		return err
	}
	defer buf.release()
	var data *byte
	var length uint32
	if err := buf.invoke(3, uintptr(unsafe.Pointer(&data)), 0, uintptr(unsafe.Pointer(&length))); err != nil {
		return err
	}
	defer buf.invoke(4)
	if data == nil || int64(length) < int64(stride)*int64(h) {
		return ErrCamera
	}
	s.frame(unsafe.Slice(data, length), w, h, stride, 1, 0)
	return nil
}
