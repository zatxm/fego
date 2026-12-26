//go:build darwin && !ios

package qr

import (
	"runtime"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

func send(id objc.ID, name string, args ...any) objc.ID {
	return id.Send(objc.RegisterName(name), args...)
}
func class(name string) objc.ID { return objc.ID(objc.GetClass(name)) }
func str(v string) objc.ID      { return send(class("NSString"), "stringWithUTF8String:", v) }

var (
	delegates                sync.Map
	queueCreate              func(string, uintptr) uintptr
	queueRelease             func(uintptr)
	imageBuffer              func(objc.ID) uintptr
	lockPixels, unlockPixels func(uintptr, uintptr) int32
	base                     func(uintptr) *byte
	width, height, pitch     func(uintptr) int
	format                   func(uintptr) uint32
)

const bgra = 0x42475241

var loadAV = sync.OnceValues(func() (objc.Class, error) {
	for _, name := range []string{"AVFoundation", "CoreMedia", "CoreVideo"} {
		if _, err := purego.Dlopen("/System/Library/Frameworks/"+name+".framework/"+name, purego.RTLD_NOW|purego.RTLD_GLOBAL); err != nil {
			return 0, err
		}
	}
	for symbol, target := range map[string]any{
		"dispatch_queue_create": &queueCreate, "dispatch_release": &queueRelease,
		"CMSampleBufferGetImageBuffer": &imageBuffer,
		"CVPixelBufferLockBaseAddress": &lockPixels, "CVPixelBufferUnlockBaseAddress": &unlockPixels,
		"CVPixelBufferGetBaseAddress": &base, "CVPixelBufferGetWidth": &width,
		"CVPixelBufferGetHeight": &height, "CVPixelBufferGetBytesPerRow": &pitch,
		"CVPixelBufferGetPixelFormatType": &format,
	} {
		addr, err := purego.Dlsym(purego.RTLD_DEFAULT, symbol)
		if err != nil {
			return 0, err
		}
		purego.RegisterFunc(target, addr)
	}
	return objc.RegisterClass("FegoQRDelegate", objc.GetClass("NSObject"),
		[]*objc.Protocol{objc.GetProtocol("AVCaptureVideoDataOutputSampleBufferDelegate")}, nil,
		[]objc.MethodDef{{Cmd: objc.RegisterName("captureOutput:didOutputSampleBuffer:fromConnection:"), Fn: sampleFrame}})
})

func sampleFrame(self objc.ID, _ objc.SEL, _ objc.ID, sample objc.ID, _ objc.ID) {
	v, ok := delegates.Load(self)
	if !ok {
		return
	}
	p := imageBuffer(sample)
	if p == 0 || format(p) != bgra || lockPixels(p, 1) != 0 {
		return
	}
	defer unlockPixels(p, 1)
	w, h, stride, data := width(p), height(p), pitch(p), base(p)
	if data == nil || !validSize(w, h) || stride < w*4 || stride > (64<<20)/h {
		return
	}
	// Sample green from the packed buffer without allocating another full frame.
	v.(*stream).frame(unsafe.Slice(data, stride*h)[1:], w, h, stride, 4, 0)
}

func capture(s *stream, index int) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	delegateClass, err := loadAV()
	if err != nil {
		return err
	}
	pool := send(class("NSAutoreleasePool"), "new")
	defer send(pool, "drain")
	bundle := send(class("NSBundle"), "mainBundle")
	if send(bundle, "objectForInfoDictionaryKey:", str("NSCameraUsageDescription")) == 0 {
		return ErrPermission
	}
	video := str("vide")
	cameras := class("AVCaptureDevice")
	switch send(cameras, "authorizationStatusForMediaType:", video) {
	case 0:
		result := make(chan bool, 1)
		block := objc.NewBlock(func(_ objc.Block, granted bool) { result <- granted })
		send(cameras, "requestAccessForMediaType:completionHandler:", video, block)
		block.Release()
		select {
		case ok := <-result:
			if !ok {
				return ErrPermission
			}
		case <-s.ctx.Done():
			return nil
		}
	case 3:
	default:
		return ErrPermission
	}
	devices := send(cameras, "devicesWithMediaType:", video)
	count := int(send(devices, "count"))
	if count == 0 {
		return ErrCamera
	}
	device := send(devices, "objectAtIndex:", uintptr(index%count))
	input := send(class("AVCaptureDeviceInput"), "deviceInputWithDevice:error:", device, uintptr(0))
	session := send(class("AVCaptureSession"), "new")
	defer send(session, "release")
	if input == 0 || send(session, "canAddInput:", input)&255 == 0 {
		return ErrCamera
	}
	send(session, "addInput:", input)
	preset := str("AVCaptureSessionPreset1280x720")
	if send(session, "canSetSessionPreset:", preset)&255 != 0 {
		send(session, "setSessionPreset:", preset)
	}
	output := send(class("AVCaptureVideoDataOutput"), "new")
	defer send(output, "release")
	if send(session, "canAddOutput:", output)&255 == 0 {
		return ErrCamera
	}
	send(output, "setAlwaysDiscardsLateVideoFrames:", true)
	pixelType := send(class("NSNumber"), "numberWithUnsignedInt:", uint32(bgra))
	settings := send(class("NSDictionary"), "dictionaryWithObject:forKey:", pixelType, str("PixelFormatType"))
	send(output, "setVideoSettings:", settings)
	send(session, "addOutput:", output)
	q := queueCreate("org.fego.qr", 0)
	if q == 0 {
		return ErrCamera
	}
	defer queueRelease(q)
	delegate := send(objc.ID(delegateClass), "new")
	defer send(delegate, "release")
	delegates.Store(delegate, s)
	defer delegates.Delete(delegate)
	send(output, "setSampleBufferDelegate:queue:", delegate, q)
	defer send(output, "setSampleBufferDelegate:queue:", objc.ID(0), uintptr(0))
	send(session, "startRunning")
	defer send(session, "stopRunning")
	s.info(count, false)
	timer := time.NewTicker(time.Second)
	defer timer.Stop()
	start := time.Now()
	for {
		select {
		case <-s.ctx.Done():
			return nil
		case <-timer.C:
			s.mu.Lock()
			last := s.last
			s.mu.Unlock()
			if last.IsZero() {
				last = start
			}
			if send(session, "isRunning")&255 == 0 || time.Since(last) > 5*time.Second {
				return ErrCamera
			}
		}
	}
}
