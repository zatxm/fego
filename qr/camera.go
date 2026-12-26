package qr

import (
	"context"
	"errors"
	"image"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zatxm/fego/v26/ui"
)

// Options configures the camera dialog. Empty labels use English defaults.
// PickImage, when provided, opens the host's existing image chooser instead.
type Options struct {
	Title, SwitchLabel, TorchLabel, ImageLabel string
	PickImage                                  func()
}

var (
	active     atomic.Pointer[stream]
	sequence   atomic.Int64
	nextDevice = errors.New("qr: change camera")
)

type stream struct {
	ctx     context.Context
	stop    context.CancelCauseFunc
	id      int64
	light   chan bool
	info    func(int, bool)
	preview func(*image.RGBA)
	pending atomic.Bool
	mu      sync.Mutex
	last    time.Time
	pixels  []byte
	spare   *image.RGBA
	small   bool
	text    string
}

func newStream(ctx context.Context) *stream {
	ctx, cancel := context.WithCancelCause(ctx)
	return &stream{ctx: ctx, stop: cancel, id: sequence.Add(1), light: make(chan bool, 1)}
}

// Each backend owns its device until capture returns. Generation IDs reject
// callbacks from a previous camera after a switch or an interrupted permission prompt.
func current(id int64) *stream {
	s := active.Load()
	if s != nil && s.id == id && s.ctx.Err() == nil {
		return s
	}
	return nil
}

var decoded = errors.New("qr: decoded")

func (s *stream) run(index int, capture func(*stream, int) error) (string, error) {
	if !active.CompareAndSwap(nil, s) {
		return "", ErrBusy
	}
	defer active.CompareAndSwap(s, nil)
	if s.ctx.Err() == nil {
		s.stop(capture(s, index))
	}
	err := context.Cause(s.ctx)
	if err == decoded {
		return s.text, nil
	}
	return "", err
}

// frame borrows the luminance plane for this call only. Use the same square
// for decoding and preview. Never enqueue camera buffers on the UI thread.
func (s *stream) frame(src []byte, w, h, stride, step, rotation int) {
	if !s.mu.TryLock() {
		return
	}
	defer s.mu.Unlock()
	if s.ctx.Err() != nil || time.Since(s.last) < 125*time.Millisecond {
		return
	}
	if !validSize(w, h) || step < 1 || step > 4 || stride < w*step || stride > 1<<20 || len(src) < (h-1)*stride+(w-1)*step+1 {
		return
	}
	s.last = time.Now()
	size := min(w, h)
	// Dense codes need the full resolution. Large, sharply rendered codes
	// can be easier to locate at preview resolution.
	n := min(size, 720)
	if s.small {
		n = min(n, 320)
	}
	s.small = !s.small
	if cap(s.pixels) < n*n {
		s.pixels = make([]byte, n*n)
	}
	pix := s.pixels[:n*n]
	for y := range n {
		offset := ((h-size)/2+y*size/n)*stride + (w-size)/2*step
		row := pix[y*n : (y+1)*n]
		if step == 1 && n == size {
			copy(row, src[offset:offset+n])
			continue
		}
		for x := range row {
			row[x] = src[offset+x*size/n*step]
		}
	}
	if text, err := decodeGray(pix, n, n); err == nil {
		s.text = text
		s.stop(decoded)
		return
	}
	if s.preview != nil && s.pending.CompareAndSwap(false, true) {
		s.preview(thumbnail(s.spare, pix, n, rotation))
	}
}

func thumbnail(dst *image.RGBA, src []byte, n, rotation int) *image.RGBA {
	side := min(320, n)
	if dst == nil || dst.Rect.Dx() != side {
		dst = image.NewRGBA(image.Rect(0, 0, side, side))
	}
	for y := range side {
		for x := range side {
			i, j := x*n/side, y*n/side
			switch rotation {
			case 90:
				i, j = j, n-1-i
			case 180:
				i, j = n-1-i, n-1-j
			case 270:
				i, j = n-1-j, i
			}
			v := src[j*n+i]
			p := dst.Pix[(y*side+x)*4:]
			p[0], p[1], p[2], p[3] = v, v, v, 255
		}
	}
	return dst
}

// ShowCamera opens a scanner on the UI thread. While mounted, the window calls
// done once on success, failure or cancellation. Choosing an image
// invokes PickImage in place of done. Closing or replacing the dialog stops capture.
func ShowCamera(ctx context.Context, doc *ui.Document, o Options, done func(string, error)) {
	showCamera(ctx, doc, o, done, capture)
}

func showCamera(ctx context.Context, doc *ui.Document, o Options, done func(string, error), capture func(*stream, int) error) {
	if ctx.Err() != nil {
		done("", ctx.Err())
		return
	}
	post := doc.Dispatcher()
	if post == nil {
		done("", ErrUnsupported)
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	var frame *image.RGBA
	view := ui.Canvas(300, 264, func(p *ui.Painter) {
		b := p.Bounds()
		d := min(b.W, b.H)
		r := ui.Rect{X: (b.W - d) / 2, Y: (b.H - d) / 2, W: d, H: d}
		p.Rect(r, ui.RGB(24, 24, 24))
		if frame != nil {
			p.Image(frame, r)
		}
		for _, dx := range []float32{-1, 1} {
			for _, dy := range []float32{-1, 1} {
				x, y := r.X+d/2+dx*(d/2-5), r.Y+d/2+dy*(d/2-5)
				p.Line(x, y, x-dx*20, y, 3, ui.RGB(255, 255, 255))
				p.Line(x, y, x, y-dy*20, 3, ui.RGB(255, 255, 255))
			}
		}
	}).FillWidth()
	var running *stream
	var picking, closed bool
	change := ui.Button(or(o.SwitchLabel, "Switch camera"), func() {
		if running != nil {
			running.stop(nextDevice)
		}
	}).Hidden(true)
	torch := ui.Switch(or(o.TorchLabel, "Flashlight"), false).OnToggle(func(on bool) {
		// Keep the last toggle while the device is busy.
		select {
		case <-running.light:
		default:
		}
		running.light <- on
	}).Hidden(true)
	actions := []*ui.Element{change, torch}
	if o.PickImage != nil {
		actions = append(actions, ui.Button(or(o.ImageLabel, "Choose image"), func() { picking = true; doc.CloseDialog() }))
	}
	panel := ui.Dialog(or(o.Title, "Scan QR code"), view, actions...).Width(388).Padding(16)
	doc.ShowDialogWithDismiss(panel, func() { closed = true; cancel(); frame = nil })
	var start func(int)
	start = func(index int) {
		s := newStream(ctx)
		running = s
		torch.SetChecked(false)
		frame = nil
		view.Refresh()
		change.Hidden(true)
		torch.Hidden(true)
		s.info = func(count int, hasLight bool) {
			post(func() {
				if !closed && running == s {
					change.Hidden(count < 2)
					torch.Hidden(!hasLight)
				}
			})
		}
		s.preview = func(img *image.RGBA) {
			post(func() {
				if !closed && running == s {
					s.spare, frame = frame, img
					view.Refresh()
				}
				s.pending.Store(false)
			})
		}
		go func() {
			text, err := s.run(index, capture)
			s.stop(nil)
			post(func() {
				if !closed && ctx.Err() == nil && err == nextDevice {
					start(index + 1)
					return
				}
				if ctx.Err() != nil {
					text, err = "", ctx.Err()
				}
				if !closed {
					doc.CloseDialog()
				}
				if picking {
					o.PickImage()
				} else {
					done(text, err)
				}
			})
		}()
	}
	start(0)
}

func or(s, fallback string) string {
	if s != "" {
		return s
	}
	return fallback
}
