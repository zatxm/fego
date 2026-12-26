package qr

import (
	"bytes"
	"context"
	"image"
	"image/draw"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/qrcode"
	"github.com/zatxm/fego/v26"
	"github.com/zatxm/fego/v26/ui"
)

const message = "https://example.org/qr?x=42"

func code(t *testing.T) *image.Gray {
	t.Helper()
	m, err := qrcode.NewQRCodeWriter().EncodeWithoutHint(message, gozxing.BarcodeFormat_QR_CODE, 240, 240)
	if err != nil {
		t.Fatal(err)
	}
	g := image.NewGray(m.Bounds())
	draw.Draw(g, g.Rect, m, image.Point{}, draw.Src)
	return g
}

func TestImages(t *testing.T) {
	g := code(t)
	for _, encode := range []func(*bytes.Buffer) error{
		func(b *bytes.Buffer) error { return png.Encode(b, g) },
		func(b *bytes.Buffer) error { return jpeg.Encode(b, g, nil) },
	} {
		var b bytes.Buffer
		if err := encode(&b); err != nil {
			t.Fatal(err)
		}
		if text, err := Decode(b.Bytes()); err != nil || text != message {
			t.Fatal(text, err)
		}
	}
	var file bytes.Buffer
	if err := png.Encode(&file, g); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "test.png")
	if err := os.WriteFile(path, file.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if text, err := DecodeFile(path); err != nil || text != message {
		t.Fatal(text, err)
	}
	for i := range g.Pix {
		g.Pix[i] = ^g.Pix[i]
	}
	before := bytes.Clone(g.Pix)
	if text, err := DecodeImage(g); err != nil || text != message || !bytes.Equal(g.Pix, before) {
		t.Fatal(text, err)
	}
	if _, err := Decode([]byte("invalid")); err != ErrImage {
		t.Fatal(err)
	}
	if _, err := DecodeImage(&image.Gray{Rect: image.Rect(0, 0, 5000, 5000)}); err != ErrImage {
		t.Fatal(err)
	}
	if _, err := DecodeImage(image.NewGray(g.Rect)); err != ErrNotFound {
		t.Fatal(err)
	}
}

func TestCameraPlanes(t *testing.T) {
	g := code(t)
	const w, h = 344, 240
	for _, step := range []int{1, 2, 4} {
		stride := w*step + 16
		buf := make([]byte, stride*h)
		for y := range h {
			for x := range h {
				buf[y*stride+((w-h)/2+x)*step] = g.GrayAt(y, h-1-x).Y
			}
		}
		s := newStream(t.Context())
		s.frame(buf[:w*h/2], w, h, stride, step, 90)
		if !s.last.IsZero() {
			t.Fatal("short frame accepted")
		}
		s.frame(buf, w, h, stride, step, 90)
		if context.Cause(s.ctx) != decoded || s.text != message {
			t.Fatalf("step %d: %v", step, context.Cause(s.ctx))
		}
	}
}

func TestPreview(t *testing.T) {
	g := []byte{1, 2, 3, 4}
	var img *image.RGBA
	for i, want := range []byte{1, 3, 4, 2} {
		img = thumbnail(img, g, 2, i*90)
		if got := img.RGBAAt(0, 0); got.R != want || got.A != 255 {
			t.Fatal(got)
		}
	}
	s := newStream(t.Context())
	defer s.stop(nil)
	calls := 0
	s.preview = func(*image.RGBA) { calls++ }
	for range 3 {
		s.last = time.Time{}
		s.frame(g, 2, 2, 2, 1, 0)
	}
	if calls != 1 {
		t.Fatalf("queued %d previews", calls)
	}
}

type testHost struct {
	*ui.Tester
	queue chan func()
	nodes []fego.AccessNode
}

func (h *testHost) SetAccessibility(nodes []fego.AccessNode) { h.nodes = nodes }
func (h *testHost) Update(fn func())                         { h.queue <- fn }

func TestScannerDialog(t *testing.T) {
	for _, action := range []string{"read", "replace", "deny", "switch", "cancel", "image"} {
		t.Run(action, func(t *testing.T) {
			g := code(t)
			doc := ui.View(ui.Text("Example"))
			h := &testHost{Tester: &ui.Tester{Document: doc, Width: 320, Height: 560, Scale: 1}, queue: make(chan func(), 12)}
			doc.Mount(h)
			defer h.Close()
			var result string
			var err error
			calls := 0
			var id int64
			click := func(label string) {
				for _, node := range h.nodes {
					if node.Label == label {
						point := node.Bounds.Min.Add(node.Bounds.Size().Div(2))
						h.Click(float32(point.X), float32(point.Y))
						return
					}
				}
				t.Fatal("missing action", label)
			}
			showCamera(t.Context(), doc, Options{PickImage: func() { result = "image"; calls++ }},
				func(v string, e error) { result, err = v, e; calls++ },
				func(s *stream, index int) error {
					if current(s.id) != s || current(id) != nil {
						t.Error("incorrect active camera")
					}
					id = s.id
					s.info(2, true)
					switch action {
					case "deny":
						return ErrPermission
					case "image":
						h.Update(func() { click("Choose image") })
						<-s.ctx.Done()
						return nil
					case "switch":
						if index == 0 {
							h.Update(func() { click("Flashlight") })
							select {
							case on := <-s.light:
								if !on {
									t.Error("expected light on")
								}
							case <-s.ctx.Done():
								return nil
							}
							h.Update(func() { click("Switch camera") })
							<-s.ctx.Done()
							return nil
						}
					case "replace", "cancel":
						h.Update(func() {
							if action == "replace" {
								doc.ShowDialog(ui.Dialog("Other", ui.Text("Hello")))
							} else {
								doc.CloseDialog()
							}
						})
						<-s.ctx.Done()
						return nil
					}
					s.frame(g.Pix, 240, 240, g.Stride, 1, 0)
					return nil
				})
			timeout := time.After(4 * time.Second)
			for calls == 0 {
				select {
				case f := <-h.queue:
					f()
					h.Step()
				case <-timeout:
					t.Fatal("dialog hung")
				}
			}
			if current(id) != nil || active.Load() != nil || calls != 1 || doc.OverlayOpen() != (action == "replace") {
				t.Fatal("scanner not released or wrong dialog closed")
			}
			switch action {
			case "image":
				if result != "image" || err != nil {
					t.Fatal(result, err)
				}
			case "read", "switch":
				if result != message || err != nil {
					t.Fatal(result, err)
				}
			case "deny":
				if result != "" || err != ErrPermission {
					t.Fatal(result, err)
				}
			default:
				if result != "" || err != context.Canceled {
					t.Fatal(result, err)
				}
			}
		})
	}
}
