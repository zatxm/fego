package ui

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"math"
	"math/rand/v2"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
	"unsafe"

	"github.com/zatxm/fego/v26"
)

func TestElementSize(t *testing.T) {
	t.Logf("Element=%d style=%d widget=%d richState=%d inputState=%d bytes",
		unsafe.Sizeof(Element{}), unsafe.Sizeof(style{}), unsafe.Sizeof(widget{}),
		unsafe.Sizeof(richState{}), unsafe.Sizeof(inputState{}))
	if n := unsafe.Sizeof(Element{}); n > 240 {
		t.Fatalf("Element size %d exceeds 240 bytes", n)
	}
	if n := unsafe.Sizeof(style{}); n > 80 {
		t.Fatalf("style size %d exceeds 80 bytes", n)
	}
	if n := unsafe.Sizeof(widget{}); n > 208 {
		t.Fatalf("widget size %d exceeds 208 bytes", n)
	}
}

func TestOptionalCanvasState(t *testing.T) {
	button, input := Button("Next", nil), TextInput("query")
	for _, e := range []*Element{button, input, Text("label").Label("name"), RichText(), Progress(.5), Image(nil), Canvas(1, 1, nil)} {
		if e.canvasState != &noCanvas {
			t.Fatalf("kind %v allocated unused canvas state", e.kind)
		}
	}
	img := Image(image.Opaque)
	canvas := Canvas(1, 1, func(*Painter) {})
	state := canvas.ownCanvas()
	state.onHover = func(float32, float32) {}
	button.ownCanvas().onNavigate = func(string) {}
	input.ownCanvas().onNavigate = func(string) {}
	if img.bitmap != image.Opaque || img.draw != nil || canvas.draw == nil || canvas.bitmap != nil ||
		button.onNavigate == nil || input.onNavigate == nil || button.canvasState == input.canvasState ||
		input.inputState == &noInput || canvas.ownCanvas() != state || !reflect.ValueOf(noCanvas).IsZero() {
		t.Fatal("canvas fields must be private and preserve existing control state")
	}
}

func TestOptionalWidgetState(t *testing.T) {
	var zeroLabel, zeroTip Element
	zeroLabel.Label("name")
	zeroTip.Tooltip("hint")
	if zeroLabel.label != "name" || zeroTip.tooltip != "hint" {
		t.Fatal("label and tooltip setters failed on a zero element")
	}
	a, b := Text("a").Tooltip("").Label(""), Text("b")
	if a.widget != &noWidget || b.widget != &noWidget {
		t.Fatal("empty label or tooltip allocated private state")
	}
	a.Label("name").Tooltip("hint")
	if a.label != "name" || a.tooltip != "hint" || a.richState != &noRich || a.inputState != &noInput {
		t.Fatal("label and tooltip should only require base widget state")
	}
	a.Label("").Tooltip("").Placeholder("value").OnLink(func(string) {})
	if a.label != "" || a.tooltip != "" || a.placeholder != "value" || a.onLink == nil ||
		b.label != "" || b.tooltip != "" || b.placeholder != "" || b.onLink != nil {
		t.Fatal("optional element setters leaked state")
	}
	rich, input := RichText(Span{Text: "rich"}), TextInput("entry")
	if rich.inputState != &noInput || rich.richState == &noRich ||
		input.inputState == &noInput || input.richState != &noRich {
		t.Fatal("controls should only own their specialized state")
	}
}

func TestPlainMarkdownMatchesSingleSpan(t *testing.T) {
	const content = "One line 中文"
	onLink := func(string) { t.Fatal("plain label opened a link") }
	for _, scale := range []float32{1, 1.25, 2} {
		plain := (markdownBlock{text: content}).element(onLink, false)
		rich := RichText(Span{Text: content}).OnLink(onLink)
		if plain.kind != kText || plain.widget != &noWidget || !plain.interactive() {
			t.Fatal("plain Markdown did not retain lightweight text and hit testing")
		}
		// Stretch the height so centering the text would move its baseline.
		got := newScrollScreen(View(Row(plain.Height(56))), scale, false)
		want := newScrollScreen(View(Row(rich.Height(56))), scale, false)
		if plain.rect != rich.rect || !bytes.Equal(got.img.Pix, want.img.Pix) {
			t.Errorf("single-span geometry or pixels changed at scale %g", scale)
		}
		got.Close()
		want.Close()
	}
	for _, text := range []string{"**bold**", "_italic_", "[link](https://example.com)", "plain **bold**"} {
		if (markdownBlock{text: text}).element(onLink, false).kind != kRichText {
			t.Errorf("lost inline formatting for %q", text)
		}
	}
	if (markdownBlock{text: content}).element(nil, true).richWrap == nil {
		t.Fatal("wrapped Markdown lost its reflow state")
	}
}

func TestRebuildTreeRejectsInvalidNodes(t *testing.T) {
	reject := func(t *testing.T, fn func()) {
		t.Helper()
		defer func() {
			if got := recover(); got != "ui: tree nodes must be non-nil and have one parent" {
				t.Fatalf("unexpected panic: %v", got)
			}
		}()
		fn()
	}
	for _, count := range []int{1, 31, 32, 33, 129} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			nodes := make([]*TreeNode, count)
			for i := range nodes {
				nodes[i] = &TreeNode{Label: "same label"}
			}
			reject(t, func() { Tree(append(nodes, nil)...) })
			reject(t, func() { Tree(append(nodes, nodes[0])...) })

			// A collapsed cycle is not visible. Walk a single branch
			// through the scan/table transition and subsequent table growth.
			for i, node := range nodes {
				node.Children = []*TreeNode{nodes[(i+1)%count]}
			}
			tree := Tree(nodes[0])
			for _, node := range nodes[:count-1] {
				tree.expanded[node] = true
			}
			tree.rebuildTree()
			if len(tree.visibleTree) != count || tree.visibleTree[count-1] != (treeRow{nodes[count-1], count - 1}) {
				t.Fatal("visible path changed")
			}
			tree.expanded[nodes[count-1]] = true
			reject(t, tree.rebuildTree)
		})
	}
}

func TestVerticalStripsMatchPixelBlend(t *testing.T) {
	for _, width := range []int{1, 2} {
		for _, alpha := range []uint8{1, 128, 254, 255} {
			a := image.NewRGBA(image.Rect(-3, 2, 6, 608))
			for y := 10; y < 600; y++ {
				pixel := RGBA(byte(y/8), byte(y/17), 39, byte(y/11))
				a.SetRGBA(0, y, pixel)
				a.SetRGBA(1, y, pixel)
			}
			b := image.NewRGBA(a.Rect)
			copy(b.Pix, a.Pix)
			clip := image.Rect(0, 4, width, 605)
			ink := RGBA(171, 34, 193, alpha)
			(&Painter{dst: a, clip: clip}).fillPixels(a.Rect, ink)
			q := Painter{dst: b, clip: clip}
			for y := clip.Min.Y; y < clip.Max.Y; y++ {
				for x := clip.Min.X; x < clip.Max.X; x++ {
					q.pixel(x, y, ink)
				}
			}
			if !bytes.Equal(a.Pix, b.Pix) {
				t.Fatalf("strip differs from scalar fill for width=%d alpha=%d", width, alpha)
			}
		}
	}
}

func TestPathDirtyMaskMatchesClean(t *testing.T) {
	// Cover both fixed and floating point rasterization, including a stroke
	// whose non-zero mask origin requires a translated draw.
	for _, w := range []int{157, 613} {
		var path Path
		path.MoveTo(7, 8)
		path.QuadTo(float32(w/2), 91, float32(w+7), 8)
		path.LineTo(float32(w+7), 103)
		path.CubicTo(77, 50, 20, 60, 7, 103)
		path.Close()
		bounds := image.Rect(0, 0, w+16, 112)
		ink := RGB(31, 73, 123)
		for _, stroke := range []bool{false, true} {
			newPainter := func() *Painter {
				return &Painter{dst: image.NewRGBA(bounds), clip: bounds, scale: 1}
			}
			paint := func(initial byte) ([]byte, []byte) {
				p := newPainter()
				r := image.Rect(7, 8, w+7, 103)
				var b strokeScratch
				if stroke {
					r = b.build(&path, 3, 1, Point{})
				}
				pix := bytes.Repeat([]byte{initial}, r.Dx()*r.Dy())
				if stroke {
					mask := image.Alpha{Pix: pix, Stride: r.Dx(), Rect: r}
					b.rasterize(&mask)
					p.blendMask(&mask, image.Point{}, ink)
				} else {
					var fs fillScratch
					fs.mask.Pix = pix[:0]
					p.fillPathBand(&fs, &path, ink, r)
				}
				return pix, p.dst.Pix
			}
			clean, want := paint(0)
			dirty, got := paint(0xaa)
			if !bytes.Equal(clean, dirty) || !bytes.Equal(want, got) {
				t.Fatalf("previous mask data affected pixels: width=%d stroke=%t", w, stroke)
			}
			p := newPainter()
			if stroke {
				p.StrokePath(&path, 3, ink)
			} else {
				p.FillPath(&path, ink)
			}
			if !bytes.Equal(p.dst.Pix, want) {
				t.Fatalf("pooled path differs from clean raster: width=%d stroke=%t", w, stroke)
			}
		}
	}
}

func TestPathScratchTrim(t *testing.T) {
	var b strokeScratch
	b.resizeMask(image.Rect(0, 0, 256, 128))
	b.raster.Reset(256, 128)
	b.points = make([]strokePoint, 0, 4096)
	b.outline = make([]Point, 0, 4097)
	b.starts = make([]int, 0, 4096)
	b.trim()
	if cap(b.mask.Pix) != 32<<10 || b.raster.Bounds() != b.mask.Rect ||
		b.points == nil || b.outline != nil || b.starts == nil {
		t.Fatal("trim must keep reusable buffers up to the limit")
	}
	b.resizeMask(image.Rect(0, 0, 256, 129))
	b.mask.Pix = b.mask.Pix[:1]
	b.points = make([]strokePoint, 0, 4097)
	b.outline = make([]Point, 0, 4096)
	b.starts = make([]int, 0, 4097)
	b.trim()
	if b.mask.Pix != nil || !reflect.ValueOf(b.raster).IsZero() ||
		b.points != nil || b.outline == nil || b.starts != nil {
		t.Fatal("trim retained oversized buffers")
	}
}

func TestBlendMaskMatchesPixel(t *testing.T) {
	mask := image.NewAlpha(image.Rect(-7, 4, 262, 11))
	for i := range mask.Pix {
		mask.Pix[i] = byte(i)
	}
	at := image.Pt(11, -9)
	for _, alpha := range []byte{0, 1, 77, 128, 254, 255} {
		a := image.NewRGBA(image.Rect(2, -6, 268, 6))
		b := image.NewRGBA(a.Rect)
		for i := range a.Pix {
			a.Pix[i] = byte(37*i + i/7)
		}
		copy(b.Pix, a.Pix)
		clip := image.Rect(8, -4, 270, 1)
		ink := RGBA(37, 219, 97, alpha)
		(&Painter{dst: a, clip: clip}).blendMask(mask, at, ink)
		q := Painter{dst: b, clip: clip}
		r := mask.Rect.Add(at).Intersect(clip).Intersect(b.Rect)
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				c := ink
				c.A = byte((int(mask.AlphaAt(x-at.X, y-at.Y).A)*int(alpha) + 127) / 255)
				q.pixel(x, y, c)
			}
		}
		if !bytes.Equal(a.Pix, b.Pix) {
			t.Fatalf("mask differs from scalar blend for alpha=%d", alpha)
		}
	}
}

func lineReference(p *Painter, x1, y1, x2, y2, width float32, c Color) {
	x1 = (x1 + p.originX) * p.scale
	y1 = (y1 + p.originY) * p.scale
	x2 = (x2 + p.originX) * p.scale
	y2 = (y2 + p.originY) * p.scale
	width *= p.scale
	r := image.Rect(int(math.Floor(float64(min(x1, x2)-width))), int(math.Floor(float64(min(y1, y2)-width))), int(math.Ceil(float64(max(x1, x2)+width))), int(math.Ceil(float64(max(y1, y2)+width)))).Intersect(p.clip).Intersect(p.dst.Rect)
	dx, dy := x2-x1, y2-y1
	length := float32(dx*dx) + float32(dy*dy)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			px, py := float32(x)+.5, float32(y)+.5
			t := float32(0)
			if length > 0 {
				t = max(0, min(1, (float32((px-x1)*dx)+float32((py-y1)*dy))/length))
			}
			a, b := px-(x1+float32(t*dx)), py-(y1+float32(t*dy))
			cov := max(float32(0), min(float32(1), width/2+.5-float32(math.Sqrt(float64(float32(a*a)+float32(b*b))))))
			if cov > 0 {
				cc := c
				cc.A = uint8(float32(c.A) * cov)
				p.pixel(x, y, cc)
			}
		}
	}
}
func imageReference(p *Painter, img image.Image, r Rect) {
	if img == nil {
		return
	}
	r.X += p.originX
	r.Y += p.originY
	dst := r.pixels(p.scale)
	clip := dst.Intersect(p.clip).Intersect(p.dst.Rect)
	if clip.Empty() {
		return
	}
	src := img.Bounds()
	sample := func(i, src, dst int) int {
		if src > dst {
			return (2*i + 1) * src / (2 * dst)
		}
		return i * src / dst
	}
	for y := clip.Min.Y; y < clip.Max.Y; y++ {
		sy := src.Min.Y + sample(y-dst.Min.Y, src.Dy(), dst.Dy())
		for x := clip.Min.X; x < clip.Max.X; x++ {
			sx := src.Min.X + sample(x-dst.Min.X, src.Dx(), dst.Dx())
			c := color.NRGBAModel.Convert(img.At(sx, sy)).(color.NRGBA)
			p.pixel(x, y, Color{R: c.R, G: c.G, B: c.B, A: c.A})
		}
	}
}
func TestLineSpanMatchesReference(t *testing.T) {
	for _, scale := range []float32{.75, 1, 1.25, 1.5, 2} {
		for i := range 90 {
			a := image.NewRGBA(image.Rect(-3, 7, 127, 109))
			for j := range a.Pix {
				a.Pix[j] = byte(j * 31)
			}
			b := image.NewRGBA(a.Rect)
			copy(b.Pix, a.Pix)
			p := &Painter{dst: a, clip: image.Rect(2, 10, 118, 101), scale: scale, originX: 1.25, originY: -2.5}
			q := *p
			q.dst = b
			x1, y1, x2, y2 := float32(i*37%153-20), float32(i*19%147-20), float32(i*11%153-20), float32(i*29%147-20)
			if i%3 == 0 {
				x2 = x1
			}
			if i%7 == 0 {
				y2 = y1
			}
			width := []float32{.3, 1, 2, 5.7, 12}[i%5]
			ink := RGBA(17, 132, 231, uint8(i*37))
			if i%2 == 0 {
				ink.A = 255
			}
			p.Line(x1, y1, x2, y2, width, ink)
			lineReference(&q, x1, y1, x2, y2, width, ink)
			if !bytes.Equal(a.Pix, b.Pix) {
				for j := range a.Pix {
					if a.Pix[j] != b.Pix[j] {
						t.Fatalf("line differs scale=%v line=%d pixel=(%d,%d) channel=%d got=%d want=%d", scale, i, a.Rect.Min.X+(j%a.Stride)/4, a.Rect.Min.Y+j/a.Stride, j%4, a.Pix[j], b.Pix[j])
					}
				}
			}
		}
	}
}

func TestLineRandomizedMatchesReference(t *testing.T) {
	rng := rand.New(rand.NewPCG(0x178ef, 0x4ea8))
	a := image.NewRGBA(image.Rect(-9, -7, 29, 23))
	b := image.NewRGBA(a.Rect)
	background := make([]byte, len(a.Pix))
	for i := range background {
		background[i] = byte(i*73 + i/13)
	}
	scales := []float32{.5, .75, 1, 1.125, 1.25, 1.5, 2, 3, 4}
	widths := []float32{.1, .5, .99, 1, 1.5, 2, 3.25, 6, 12}
	for i := range 50000 {
		copy(a.Pix, background)
		copy(b.Pix, background)
		scale := scales[rng.IntN(len(scales))]
		p := Painter{dst: a, clip: a.Rect.Inset(rng.IntN(5)), scale: scale, originX: rng.Float32()*3 - 1, originY: rng.Float32()*3 - 2}
		q := p
		q.dst = b
		coord := func() float32 { return (rng.Float32()*55 - 18) / scale }
		x1, y1, x2, y2 := coord(), coord(), coord(), coord()
		width := widths[rng.IntN(len(widths))]
		if i%2 == 0 {
			width = rng.Float32() * 10
		}
		ink := RGBA(213, 47, 135, uint8(rng.Uint32()))
		if i%3 == 0 {
			ink.A = 255
		}
		switch i % 16 {
		case 0:
			x2 = x1
		case 1:
			y2 = y1
		case 2:
			x2, y2 = x1, y1
		case 3:
			y2 = math.Nextafter32(y1, y1+1)
		case 4:
			// Long lines magnify the rounding of the closest point.
			x1 *= 300
			y1 *= 300
		case 5:
			// Repeated coverage exactly on or next to an alpha boundary.
			ink.A = 255
			x1, x2 = -20, 80
			y1 = (float32(rng.IntN(12))+width*scale/2-float32(rng.IntN(255))/255)/scale - p.originY
			y2 = y1
		case 6:
			x2, y2 = x1+.001, y1-.002
		}
		p.Line(x1, y1, x2, y2, width, ink)
		lineReference(&q, x1, y1, x2, y2, width, ink)
		if !bytes.Equal(a.Pix, b.Pix) {
			for j := range a.Pix {
				if a.Pix[j] != b.Pix[j] {
					t.Fatalf("line %d scale=%g (%g,%g)-(%g,%g) width=%g alpha=%d pixel=(%d,%d) channel=%d got=%d want=%d",
						i, scale, x1, y1, x2, y2, width, ink.A, a.Rect.Min.X+j%a.Stride/4, a.Rect.Min.Y+j/a.Stride, j%4, a.Pix[j], b.Pix[j])
				}
			}
		}
	}
}

func TestLineClippedFromFarOutsideViewport(t *testing.T) {
	// With a far endpoint, float32(x1 + dx) can differ from x2 by a pixel.
	a := image.NewRGBA(image.Rect(0, 0, 30, 30))
	b := image.NewRGBA(a.Rect)
	p := &Painter{dst: a, clip: a.Rect, scale: 1}
	q := *p
	q.dst = b
	ink := RGB(0, 0, 0)
	p.Line(1<<25, 10.5, 10.7, 10.5, 1, ink)
	lineReference(&q, 1<<25, 10.5, 10.7, 10.5, 1, ink)
	if !bytes.Equal(a.Pix, b.Pix) {
		t.Fatal("clipping omitted the antialiased end of a long line")
	}
	// The rounded y1+dy can also fall outside the tight scan-line span.
	p.Line(32327168, 2369203700, 14.516994, 10.397665, 8.469843, ink)
	lineReference(&q, 32327168, 2369203700, 14.516994, 10.397665, 8.469843, ink)
	if !bytes.Equal(a.Pix, b.Pix) {
		t.Fatal("clipping omitted the rounded end of a steep line")
	}
}

func TestLineNarrowSteepMatchesReference(t *testing.T) {
	a := image.NewRGBA(image.Rect(-3, -5, 27, 16384))
	b := image.NewRGBA(a.Rect)
	for _, line := range [][5]float32{
		{7.125, 1.25, 8.95, 16381.5, 3.25},
		{9.25, 16380.5, 7.375, 1.5, 4},
		{7.25, 16390, 7.875, -7, 5.5},
		{8.875, -32000, 7.1, 32000, 3.75},
		{9.125, .5, 6.75, 16381, 2},
	} {
		for _, alpha := range []byte{151, 255} {
			for i := range a.Pix {
				a.Pix[i] = byte(73 * i)
			}
			copy(b.Pix, a.Pix)
			p := Painter{dst: a, clip: a.Rect.Inset(2), scale: 1}
			q := p
			q.dst = b
			ink := RGBA(94, 23, 167, alpha)
			p.Line(line[0], line[1], line[2], line[3], line[4], ink)
			lineReference(&q, line[0], line[1], line[2], line[3], line[4], ink)
			if !bytes.Equal(a.Pix, b.Pix) {
				t.Fatalf("steep line differs: line=%v alpha=%d", line, alpha)
			}
		}
	}
}

func TestLineLongFractionalEdges(t *testing.T) {
	a := image.NewRGBA(image.Rect(9, -5, 4110, 38))
	b := image.NewRGBA(a.Rect)
	p := &Painter{dst: a, clip: a.Rect, scale: 1}
	q := &Painter{dst: b, clip: b.Rect, scale: 1}
	for _, line := range [][5]float32{
		{1.13, 4, 4100.9, 4, 2},
		{4098.17, 5.00001, 2.41, 5.00002, 6},
		{-502.1, 2.75, 4051.4, 15.99, 3.25},
		{15.99, 1.125, 5400.3, 32.9, 11.2},
		{3333, 9.25, 25.67, -1.001, .75},
	} {
		ink := RGBA(44, 112, 233, 251)
		p.Line(line[0], line[1], line[2], line[3], line[4], ink)
		lineReference(q, line[0], line[1], line[2], line[3], line[4], ink)
		if !bytes.Equal(a.Pix, b.Pix) {
			t.Fatalf("fractional line differs from reference: %v", line)
		}
	}
}

func TestImageFastPathsMatchReference(t *testing.T) {
	r := image.Rect(3, 7, 34, 30)
	rgba := image.NewRGBA(r)
	opaque := image.NewRGBA(r)
	nrgba := image.NewNRGBA(r)
	gray := image.NewGray(r)
	alpha := image.NewAlpha(r)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			i := rgba.PixOffset(x, y)
			opaque.SetRGBA(x, y, color.RGBA{uint8(x * 3), uint8(y * 7), uint8(x + y), 255})
			for j := range 4 {
				rgba.Pix[i+j] = byte(i*37 + j*61)
				nrgba.Pix[i+j] = byte(i*19 + j*73)
			}
			gray.SetGray(x, y, color.Gray{uint8(x + y)})
			alpha.SetAlpha(x, y, color.Alpha{uint8(x * y)})
		}
	}
	var ycbcrs []image.Image
	for _, ratio := range []image.YCbCrSubsampleRatio{image.YCbCrSubsampleRatio420, image.YCbCrSubsampleRatio422, image.YCbCrSubsampleRatio444} {
		yc := image.NewYCbCr(r, ratio)
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				yc.Y[yc.YOffset(x, y)] = uint8(x*7 + y*11)
				ci := yc.COffset(x, y)
				yc.Cb[ci] = uint8(x*3 + 64)
				yc.Cr[ci] = uint8(y*5 + 96)
			}
		}
		ycbcrs = append(ycbcrs, yc, yc.SubImage(image.Rect(5, 9, 29, 26)))
	}
	sub := image.Rect(5, 9, 29, 26)
	photo := image.NewNRGBA(r)
	copy(photo.Pix, opaque.Pix)
	mixed := image.NewNRGBA(r)
	copy(mixed.Pix, photo.Pix)
	mixed.SetNRGBA(6, 10, color.NRGBA{70, 40, 120, 80})
	mixed.SetNRGBA(28, 25, color.NRGBA{210, 140, 70, 190})
	sources := append([]image.Image{rgba, opaque, nrgba, gray, alpha, rgba.SubImage(sub), opaque.SubImage(sub), photo.SubImage(sub), mixed.SubImage(sub), image.NewRGBA(image.Rectangle{})}, ycbcrs...)
	for _, src := range sources {
		for _, scale := range []float32{.75, 1, 2} {
			for _, rect := range []Rect{{2.5, 4, 73, 52}, {-11, 0, 21, 12}, {7, 14, 31, 23}, {2, 3, 15, 11}, {20, 20, 4, 3}} {
				a := image.NewRGBA(image.Rect(-3, 7, 120, 96))
				for i := range a.Pix {
					a.Pix[i] = byte(i * 13)
				}
				b := image.NewRGBA(a.Rect)
				copy(b.Pix, a.Pix)
				p := &Painter{dst: a, clip: image.Rect(8, 11, 109, 83), scale: scale, originX: 1.25, originY: 2.5}
				q := *p
				q.dst = b
				p.Image(src, rect)
				imageReference(&q, src, rect)
				if !bytes.Equal(a.Pix, b.Pix) {
					t.Fatalf("image differs %T scale=%v rect=%v", src, scale, rect)
				}
			}
		}
	}
}

func TestOpaqueImageUpscaleClippedRuns(t *testing.T) {
	src := image.NewRGBA(image.Rect(-3, 5, 4, 8))
	for i := 0; i < len(src.Pix); i += 4 {
		src.Pix[i], src.Pix[i+3] = byte(i*3), 255
	}
	a := image.NewRGBA(image.Rect(0, 0, 80, 12))
	b := image.NewRGBA(a.Rect)
	p := Painter{dst: a, scale: 1}
	q := Painter{dst: b, scale: 1}
	for _, width := range []float32{8, 14, 15, 23, 64, 87} {
		r := Rect{-2, 0, width, 11}
		for x := 0; x < 16; x++ {
			clear(a.Pix)
			clear(b.Pix)
			p.clip = image.Rect(x, 1, x+1+x%5, 10)
			q.clip = p.clip
			p.Image(src, r)
			imageReference(&q, src, r)
			if !bytes.Equal(a.Pix, b.Pix) {
				t.Fatalf("width=%g clip=%v", width, p.clip)
			}
		}
	}
	p.clip = a.Rect
	if n := testing.AllocsPerRun(20, func() { p.Image(src, Rect{0, 0, 80, 12}) }); n != 0 {
		t.Fatalf("image upscale allocated %g times", n)
	}
}

func TestChartSnapshotReuseAndShrink(t *testing.T) {
	values := make([]float64, 4096)
	values[3] = 4
	chart := LineChart(Series{Name: "owned", Values: values})
	if chart.tickLabels != [6]string{"0", "819", "1638", "2457", "3276", "4095"} {
		t.Fatalf("unexpected chart ticks %v", chart.tickLabels)
	}
	first := &chart.series[0].Values[0]
	values[3] = 9
	chart.SetSeries(Series{Name: "new", Values: values})
	if &chart.series[0].Values[0] != first || chart.series[0].Values[3] != 9 {
		t.Fatal("snapshot storage not reused")
	}
	values[3] = 17
	if chart.series[0].Values[3] != 9 {
		t.Fatal("chart borrowed mutable caller data")
	}
	chart.SetSeries(Series{Values: []float64{1, 2}})
	if chart.tickLabels != [6]string{"0", "1"} {
		t.Fatalf("outdated ticks after shrinking chart: %v", chart.tickLabels)
	}
	if cap(chart.series[0].Values) > 8 {
		t.Fatal("oversized sample buffer retained")
	}
	chart.SetSeries()
	if len(chart.series) != 0 || chart.hasData {
		t.Fatal("cleared chart retains data")
	}
}
func TestAreaChartReleasesLargePathsWhenDataShrinks(t *testing.T) {
	values := make([]float64, 1000)
	for i := range values {
		if i%2 == 0 {
			values[i] = float64(i)
		} else {
			values[i] = math.NaN()
		}
	}
	chart := AreaChart(Series{Values: values}, Series{Values: values})
	view := NewTester(chart.Element, 480, 240)
	defer view.Close()
	if len(chart.areaPaths[0].commands) < 1000 || len(chart.traces[0]) < 500 {
		t.Fatal("expected large paint buffers before replacing data")
	}
	chart.SetSeries(Series{Values: []float64{2, 4, 3}})
	if chart.traces[1] != nil || chart.areaPaths[1].commands != nil {
		t.Fatal("removed series retains paint buffers before redraw")
	}
	view.Step()
	if cap(chart.traces[0]) > 12 || cap(chart.areaPaths[0].commands) > 48 {
		t.Fatal("small dataset retains oversized paint buffers")
	}
}

func TestToggleMarkDamageMatchesFullPaint(t *testing.T) {
	for _, theme := range []Theme{Light, Dark} {
		for _, scale := range []float32{1, 1.25, 2} {
			check, radio, toggle := Checkbox("Check", false), Radio("Radio", false), Switch("Switch", false)
			h := newScrollScreen(View(Card(check, radio, toggle).Fill()).Theme(theme), scale, true)
			v := h.Document.live
			for _, checked := range []bool{true, false} {
				for _, e := range []*Element{check, radio, toggle} {
					e.SetChecked(checked)
					if len(v.dirty) != 1 || v.dirty[0].Dx() >= e.rect.pixels(scale).Dx() {
						t.Fatal("toggle repainted its full label")
					}
					h.Step()
					checkScrollPixels(t, h)
					for _, n := range h.nodes {
						if n.ID == e.id && n.Checked != checked {
							t.Fatal("accessible checked state is stale")
						}
					}
				}
			}
			h.Close()
		}
	}
}

func TestCalendarPartialUpdateMatchesFullPaint(t *testing.T) {
	date := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	calendar := Calendar(date)
	view := NewTester(calendar.Element, 380, 420)
	defer view.Close()
	for _, next := range []time.Time{date.AddDate(0, 0, 2), date.AddDate(0, 0, 27), date.AddDate(0, 1, 0), date.In(time.FixedZone("same offset", 0))} {
		calendar.SetDate(next)
		view.Step()
		got := bytes.Clone(view.img.Pix)
		calendar.showMonth(calendar.month)
		view.Step()
		if !bytes.Equal(got, view.img.Pix) {
			t.Fatal("partial calendar update differs")
		}
		for i, d := range calendar.dates {
			if !calendar.days[i].has(flagHidden) && d.Location() != next.Location() {
				t.Fatal("calendar lost date timezone")
			}
		}
	}
}
func TestEditorRuneCoordinatesAndAllocations(t *testing.T) {
	editor := CodeEditor("a中😀b\nCafe\u0301 and \xff\nlast").Fill()
	view := NewTester(editor, 480, 240)
	defer view.Close()
	v := view.Document.live
	inner := v.inputInner(editor)
	for _, x := range []float32{-100, 0, 16, 500} {
		for _, y := range []float32{-100, 40, 200, 1000} {
			if got, want := v.textPosition(editor, x, y), v.textPositionReference(editor, x, y); got != want {
				t.Fatalf("hit differs %v,%v: %d vs%d", x, y, got, want)
			}
		}
	}
	rs := []rune(editor.text)
	for cursor := -1; cursor <= len(rs)+2; cursor++ {
		editor.cursor = cursor
		prefix := rs[:max(0, min(cursor, len(rs)))]
		line := 0
		start := 0
		for i, r := range prefix {
			if r == '\n' {
				line++
				start = i + 1
			}
		}
		w, _ := v.text.Measure(string(prefix[start:]), v.font(editor), false)
		x, y := v.caretPosition(editor, inner)
		if x != inner.X+w-editor.scrollX || y != inner.Y+float32(line)*v.text.LineHeight(v.font(editor), false)-editor.scroll {
			t.Fatal("caret differs at rune", cursor)
		}
	}
	editor.SetText(strings.Repeat("line 中文\n", 30000))
	editor.cursor = utf8.RuneCountInString(editor.text)
	v.caretPosition(editor, inner)
	if n := testing.AllocsPerRun(20, func() { v.caretPosition(editor, inner) }); n != 0 {
		t.Fatal("caret allocates document-sized buffer", n)
	}
}

func (v *view) textPositionReference(e *Element, x, y float32) int {
	inner := v.inputInner(e)
	font := v.font(e)
	row := max(0, int((y-inner.Y+e.scroll)/v.text.LineHeight(font, false)))
	rs := []rune(e.text)
	start := 0
	for i, r := range rs {
		if row == 0 {
			break
		}
		if r == '\n' {
			start = i + 1
			row--
		}
	}
	if row > 0 {
		return len(rs)
	}
	end := start
	for end < len(rs) && rs[end] != '\n' {
		end++
	}
	target := x - inner.X + e.scrollX
	line := string(rs[start:end])
	if e.password {
		line = strings.Repeat("•", end-start)
	}
	return start + v.text.Hit(line, font, false, target)
}

func (v *view) paintSelectionReference(p *Painter, e *Element, inner Rect, font float32) {
	if v.focused != e || e.cursor == e.anchor {
		return
	}
	runes := []rune(e.text)
	start, end := min(e.cursor, e.anchor), max(e.cursor, e.anchor)
	lineStart := 0
	line := 0
	for i := 0; i <= len(runes); i++ {
		if i == len(runes) || runes[i] == '\n' {
			a, b := max(start, lineStart), min(end, i)
			if a < b {
				before := string(runes[lineStart:a])
				selected := string(runes[a:b])
				if e.password {
					before = strings.Repeat("•", a-lineStart)
					selected = strings.Repeat("•", b-a)
				}
				x, _ := v.text.Measure(before, font, false)
				w, _ := v.text.Measure(selected, font, false)
				lineH := v.text.LineHeight(font, false)
				p.Rect(Rect{inner.X + x - e.scrollX, inner.Y + float32(line)*lineH - e.scroll, w, lineH}, mix(v.theme.Surface, v.theme.Accent, .2))
			}
			lineStart = i + 1
			line++
		}
	}
}

func TestEditorSelectionMatchesReference(t *testing.T) {
	editor := CodeEditor("a中😀b\nCafe\u0301 and \xff\nlast\n").Fill()
	view := NewTester(editor, 480, 120)
	defer view.Close()
	v := view.Document.live
	v.focused = editor
	for _, scroll := range []float32{0, 13, 50} {
		for _, selection := range [][2]int{{0, 5}, {3, 16}, {4, 10}, {1, 1}, {0, 25}} {
			editor.scroll = scroll
			editor.anchor, editor.cursor = selection[0], min(selection[1], utf8.RuneCountInString(editor.text))
			a := image.NewRGBA(view.img.Rect)
			b := image.NewRGBA(a.Rect)
			p := &Painter{dst: a, clip: a.Rect, scale: 1, text: v.text, theme: v.theme}
			q := *p
			q.dst = b
			v.paintSelection(p, editor, v.inputInner(editor), 14)
			v.paintSelectionReference(&q, editor, v.inputInner(editor), 14)
			if !bytes.Equal(a.Pix, b.Pix) {
				t.Fatal("selection changed", scroll, selection)
			}
		}
	}
}

func roundRectReference(p *Painter, r Rect, radius float32, c Color) {
	r.X += p.originX
	r.Y += p.originY
	x0, y0, x1, y1 := r.X*p.scale, r.Y*p.scale, (r.X+r.W)*p.scale, (r.Y+r.H)*p.scale
	rad := min(radius*p.scale, (x1-x0)/2, (y1-y0)/2)
	b := r.pixels(p.scale).Intersect(p.clip).Intersect(p.dst.Rect)
	if b.Empty() || c.A == 0 {
		return
	}
	if rad <= 0 {
		p.fillPixels(b, c)
		return
	}
	for y := b.Min.Y; y < b.Max.Y; y++ {
		py := float32(y) + .5
		dy := max(y0+rad-py, py-(y1-rad), 0)
		inset := float32(0)
		if dy > 0 {
			inset = rad - float32(math.Sqrt(float64(max(0, rad*rad-dy*dy))))
		}
		lo, hi := max(b.Min.X, int(math.Ceil(float64(x0+inset)))), min(b.Max.X, int(math.Floor(float64(x1-inset))))
		if lo < hi {
			rowColor := c
			rowColor.A = uint8(float32(c.A) * min(float32(1), max(float32(0), min(py-y0+.5, y1-py+.5))))
			p.fillPixels(image.Rect(lo, y, hi, y+1), rowColor)
		}
		for _, span := range [][2]int{{b.Min.X, min(lo, b.Max.X)}, {max(hi, b.Min.X), b.Max.X}} {
			for x := span[0]; x < span[1]; x++ {
				px := float32(x) + .5
				dx := max(x0+rad-px, px-(x1-rad), 0)
				cov := min(float32(1), max(float32(0), rad+.5-float32(math.Sqrt(float64(dx*dx+dy*dy)))))
				if cov > 0 {
					cc := c
					cc.A = uint8(float32(c.A) * cov)
					p.pixel(x, y, cc)
				}
			}
		}
	}
}

func TestRoundRectBulkMatchesReference(t *testing.T) {
	for _, scale := range []float32{.75, 1, 1.25, 2} {
		for i := range 100 {
			a := image.NewRGBA(image.Rect(-3, 7, 87, 89))
			for j := range a.Pix {
				a.Pix[j] = byte(j * 31)
			}
			b := image.NewRGBA(a.Rect)
			copy(b.Pix, a.Pix)
			p := &Painter{dst: a, clip: []image.Rectangle{a.Rect, image.Rect(5, 10, 75, 76)}[i%2], scale: scale}
			q := *p
			q.dst = b
			r := []Rect{{0, 8, 74, 68}, {3.25, 9.5, 47.5, 31.25}, {-4, -7, 58, 43}, {1, 12, 2, 54}, {8, 10, 61, 1}}[i%5]
			radius := []float32{.1, .5, 1, 4, 14, 100}[i%6]
			ink := RGBA(27, 88, 171, []uint8{0, 37, 143, 255}[i%4])
			p.RoundRect(r, radius, ink)
			roundRectReference(&q, r, radius, ink)
			if !bytes.Equal(a.Pix, b.Pix) {
				t.Fatalf("round rect differs scale=%v case=%d", scale, i)
			}
		}
	}
}

func TestRoundRectClippedSpansMatchReference(t *testing.T) {
	a := image.NewRGBA(image.Rect(-4, -5, 75, 120))
	b := image.NewRGBA(a.Rect)
	for _, clip := range []image.Rectangle{
		a.Rect.Inset(-5), image.Rect(0, 8, 1, 106), image.Rect(14, -1, 65, 94), image.Rect(62, 9, 68, 103),
	} {
		for _, r := range []Rect{{0, 0, 64, 106}, {.25, -.5, 63.5, 106.75}} {
			for _, alpha := range []byte{1, 137, 255} {
				for i := range a.Pix {
					a.Pix[i] = byte(31 * i)
				}
				copy(b.Pix, a.Pix)
				p := Painter{dst: a, clip: clip, scale: 1}
				q := p
				q.dst = b
				ink := RGBA(13, 94, 201, alpha)
				p.RoundRect(r, 14, ink)
				roundRectReference(&q, r, 14, ink)
				if !bytes.Equal(a.Pix, b.Pix) {
					t.Fatalf("round rect differs: rect=%v clip=%v alpha=%d", r, clip, alpha)
				}
			}
		}
	}
}

func TestPaintContextsDoNotAllocateForOrdinaryControls(t *testing.T) {
	label := Text("Stable label")
	view := NewTester(Column(label), 240, 100)
	defer view.Close()
	label.Refresh()
	view.Step()
	if n := testing.AllocsPerRun(30, func() { label.Refresh(); view.Step() }); n != 0 {
		t.Fatalf("ordinary repaint allocated %v times", n)
	}
}

func TestCanvasContextsStayLocalAndReuseStorage(t *testing.T) {
	calls := 0
	draw := func(p *Painter) {
		heights := []float32{20, 35}
		origins := []float32{0, 32}
		if p.Bounds().H != heights[calls%2] || p.originY != origins[calls%2] {
			t.Fatal("canvas drawing context escaped its local coordinates")
		}
		calls++
		p.Rect(p.Bounds(), RGB(30, 80, 150))
	}
	root := Column(Canvas(80, 20, draw), Canvas(80, 35, draw))
	view := NewTester(root, 180, 120)
	defer view.Close()
	root.Refresh()
	view.Step()
	if n := testing.AllocsPerRun(30, func() { root.Refresh(); view.Step() }); n != 0 {
		t.Fatalf("two canvases allocated %v drawing contexts", n)
	}
}

func TestFocusRingDoesNotTintButtonContents(t *testing.T) {
	for _, scale := range []float32{1, 1.25, 2, 3} {
		for _, theme := range []Theme{Light, Dark} {
			button := Button("Focused button", nil).Width(180)
			view := NewDocumentTester(View(Column(button).Padding(12)).Theme(theme), 220, 90)
			view.Width, view.Height, view.Scale = int(220*scale), int(90*scale), scale
			view.Document.live.frame(true)
			before := view.Snapshot()
			x, y := int((button.rect.X-2)*scale), int((button.rect.Y+button.rect.H/2)*scale)
			clickElement(view, button)
			if view.Document.live.focused != button || before.RGBAAt(x, y) != view.img.RGBAAt(x, y) {
				t.Fatal("pointer focus should not draw a ring")
			}
			view.Key("Tab", false, false)
			inner := button.rect.pixels(scale).Inset(int(math.Ceil(float64(5 * scale))))
			for y := inner.Min.Y; y < inner.Max.Y; y++ {
				a, b := before.PixOffset(inner.Min.X, y), before.PixOffset(inner.Max.X, y)
				if !bytes.Equal(before.Pix[a:b], view.img.Pix[a:b]) {
					t.Fatal("focus tinted button contents")
				}
			}
			if before.RGBAAt(x, y) == view.img.RGBAAt(x, y) {
				t.Fatal("focus ring is missing")
			}
			actual := bytes.Clone(view.img.Pix)
			view.Document.live.needsLayout = true
			view.Document.live.frame(false)
			if !bytes.Equal(actual, view.img.Pix) {
				t.Fatalf("partial focus repaint differs at scale %v", scale)
			}
			view.Close()
		}
	}
}

func TestCollapsedTreeReleasesExpansionBuffer(t *testing.T) {
	root := &TreeNode{Label: "Root", Children: make([]*TreeNode, 50000)}
	for i := range root.Children {
		root.Children[i] = &TreeNode{Label: "Child"}
	}
	tree := Tree(root)
	tree.expanded[root] = true
	tree.rebuildTree()
	before := cap(tree.visibleTree)
	if len(tree.visibleTree) != 50001 {
		t.Fatal("expanded tree is incomplete")
	}
	tree.expanded[root] = false
	tree.rebuildTree()
	if len(tree.visibleTree) != 1 || tree.visibleTree[0].node != root || cap(tree.visibleTree) > 256 {
		t.Fatal("collapsed tree retained the large row buffer")
	}
	t.Logf("visible-row buffer capacity: %d → %d rows", before, cap(tree.visibleTree))
	tree.expanded[root] = true
	tree.rebuildTree()
	if len(tree.visibleTree) != 50001 || tree.visibleTree[50000].node != root.Children[49999] {
		t.Fatal("re-expansion lost nodes")
	}
}

func TestCardShadowStaysBelowRoundedCorners(t *testing.T) {
	for _, scale := range []float32{1, 1.25, 1.5, 2} {
		for _, gap := range []float32{0, CardShadowHeight} {
			card := Card().Size(140, 61).Radius(12)
			parent := Box(card).Padding(0, 0, gap, 0)
			host := NewTester(Column(parent).Padding(16), 200, 110)
			host.Width, host.Height, host.Scale = int(200*scale), int(110*scale), scale
			host.Document.live.frame(true)
			img := host.Snapshot()
			host.Close()
			r := card.Bounds().pixels(scale)
			bg := img.RGBAAt(0, 0)
			for _, x := range []int{r.Min.X + 1, r.Max.X - 2} {
				if img.RGBAAt(x, r.Max.Y-1) != bg {
					t.Errorf("shadow crosses corner at x=%d, scale=%v, gap=%v", x, scale, gap)
				}
			}
			if shadow := img.RGBAAt(r.Min.X+r.Dx()/2, r.Max.Y+1) != bg; shadow != (gap > 0) {
				t.Errorf("shadow visible=%v, scale=%v, gap=%v", shadow, scale, gap)
			}
		}
	}
}

func TestCardShadowPartialRepaintMatchesFull(t *testing.T) {
	for _, scale := range []float32{.75, 1, 1.25, 2, 3} {
		card := Card(Text("Shadow")).Size(140, 60)
		view := NewTester(Column(card).Padding(20), 240, 110)
		view.Width, view.Height, view.Scale = int(240*scale), int(110*scale), scale
		view.Document.live.frame(true)
		card.Radius(22)
		view.Step()
		actual := bytes.Clone(view.img.Pix)
		view.Document.live.needsLayout = true
		view.Document.live.frame(false)
		if !bytes.Equal(actual, view.img.Pix) {
			t.Fatalf("partial shadow repaint differs at scale %v", scale)
		}
		view.Close()
	}
}

func TestEffectBoundsSurviveNeighborRepaint(t *testing.T) {
	for _, scale := range []float32{1.25, 2, 3} {
		for _, shadow := range []bool{false, true} {
			control := Button("", nil).Size(100, 40)
			if shadow {
				control = Card().Size(100, 40)
			}
			view := NewTester(Column(control).Padding(20), 180, 100)
			defer view.Close()
			view.Width, view.Height, view.Scale = int(180*scale), int(100*scale), scale
			view.Document.live.frame(true)
			if !shadow {
				view.Document.live.focus(control)
				view.Step()
			}
			r := control.rect.pixels(scale)
			x, y := r.Min.X-int(math.Ceil(float64(2.5*scale))), (r.Min.Y+r.Max.Y)/2
			if shadow {
				x, y = (r.Min.X+r.Max.X)/2, r.Max.Y+int(math.Ceil(float64(4*scale)))
			}
			if view.img.RGBAAt(x, y) == Light.Background {
				t.Fatal("test point misses the painted effect")
			}
			before := bytes.Clone(view.img.Pix)
			view.Document.live.damage(image.Rect(x, y, x+1, y+1))
			view.Document.live.frame(false)
			if !bytes.Equal(before, view.img.Pix) {
				t.Fatalf("neighbor repaint erased an effect, scale=%v shadow=%v", scale, shadow)
			}
		}
	}
}

func TestPrimaryButtonHoverAndPressHaveDistinctFeedback(t *testing.T) {
	for _, theme := range []Theme{Light, Dark} {
		button := PrimaryButton("Action", nil).Width(150)
		view := NewDocumentTester(View(Column(button).Padding(12)).Theme(theme), 210, 90)
		x, y := int(button.rect.X+button.rect.W/2), int(button.rect.Y+3)
		normal := view.img.RGBAAt(x, y)
		view.Send(fego.Event{Kind: fego.PointerMove, X: float32(x), Y: float32(y)})
		hover := view.img.RGBAAt(x, y)
		view.Send(fego.Event{Kind: fego.PointerDown, X: float32(x), Y: float32(y), Button: 1})
		pressed := view.img.RGBAAt(x, y)
		if normal == hover || hover == pressed || normal == pressed {
			t.Fatal("primary button states have identical feedback")
		}
		view.Send(fego.Event{Kind: fego.PointerUp, X: float32(x), Y: float32(y), Button: 1})
		if view.img.RGBAAt(x, y) != hover {
			t.Fatal("released button did not restore its hover state")
		}
		view.Close()
	}
}

func TestRetainedPaintSkipsCleanUploadAndKeepsExpose(t *testing.T) {
	label := Text("before").Width(120)
	h := NewTester(Column(label).Padding(8), 240, 160)
	defer h.Close()
	v := h.Document.live
	h.damage = nil
	v.PaintIfDirty()
	if len(h.damage) != 0 {
		t.Fatal("clean invalidation uploaded unchanged pixels")
	}
	label.SetText("after")
	v.PaintIfDirty()
	if len(h.damage) == 0 {
		t.Fatal("dirty retained invalidation was dropped")
	}
	want := bytes.Clone(h.img.Pix)
	h.damage = nil
	v.PaintIfDirty()
	if len(h.damage) != 0 {
		t.Fatal("already presented changes were uploaded again")
	}
	v.Event(fego.Event{Kind: fego.Paint})
	if len(h.damage) != 1 || h.damage[0] != h.img.Rect || !bytes.Equal(want, h.img.Pix) {
		t.Fatal("native exposure did not restore the full backing image")
	}
}

func TestRichTextRetainsAccessibleText(t *testing.T) {
	text := RichText(Span{Text: "你好，"}, Span{Text: "bold", Bold: true}, Span{Text: " link", Link: "https://example.com"})
	h := newScrollScreen(View(text), 1, false)
	defer h.Close()
	if len(h.nodes) != 1 || h.nodes[0].Label != "你好，bold link" {
		t.Fatal("joined rich text label changed", h.nodes)
	}
	text.Label("Custom label")
	h.Step()
	if h.nodes[0].Label != "Custom label" {
		t.Fatal("explicit rich text label was lost", h.nodes)
	}
}

// Layout-only elements share noWidget; any write through them would leak into
// every Box and Text, so the whole package run must leave it untouched.
func TestMain(m *testing.M) {
	code := m.Run()
	if !reflect.DeepEqual(noWidget, widget{selected: -1, inputState: &inputState{}, richState: &richState{}, canvasState: &canvasState{}}) {
		fmt.Fprintf(os.Stderr, "shared widget state was modified: %+v\n", noWidget)
		code = 1
	}
	os.Exit(code)
}

func TestShortInputDamageMatchesFullPaint(t *testing.T) {
	for _, scale := range []float32{1, 1.25, 2} {
		input := TextInput("Wi").Placeholder("姓名").Width(220)
		h := newScrollScreen(View(Column(input).Padding(8)), scale, true)
		h.Click(input.rect.X+12, input.rect.Y+12)
		for _, value := range []string{"", "A", "中文", "AV", "i", "Wi", "A", "Wi", "A\u0301", "x\ty", "日本", "", "Wi"} {
			input.SetText(value)
			h.Step()
			checkScrollPixels(t, h)
		}
		input.SetText("A")
		h.Step()
		for _, d := range h.Damage() {
			if d.Dx() >= input.rect.pixels(scale).Dx()/2 {
				t.Fatalf("short cached edit repainted a full line at scale %g: %v", scale, d)
			}
		}
		checkScrollPixels(t, h)
		h.Close()
	}
}

func TestPackedBlendRoundsLikeScalar(t *testing.T) {
	for a := range 256 {
		for v := range 256 {
			base := [4]byte{byte(v), byte(255 - v), byte(v ^ 127), byte(v * 79)}
			ink := RGBA(byte(v*23), byte(v^165), byte(255-v), uint8(a))
			got := base
			blendPixel(got[:], ink)
			for i, c := range [4]byte{ink.R, ink.G, ink.B, 255} {
				if want := byte((int(c)*a + int(base[i])*(255-a) + 127) / 255); got[i] != want {
					t.Fatalf("alpha=%d base=%v ink=%v channel=%d got=%d want=%d", a, base, ink, i, got[i], want)
				}
			}
		}
	}
}

func TestChartAndPieHoverDamageMatchesFullRepaint(t *testing.T) {
	series := []Series{{Name: "A", Values: []float64{2, 8, -3, 6, 4, 9}}, {Name: "B", Values: []float64{5, 1, 7, 2, 8, 3}}}
	for _, makeChart := range []func(...Series) *Chart{LineChart, BarChart, AreaChart} {
		for _, scale := range []float32{.75, 1, 1.25, 2} {
			c := makeChart(series...)
			h := newScrollScreen(View(Column(c.Element.Fill()).Padding(8)), scale, true)
			move := func(x, y float32) {
				h.uploaded = 0
				h.Send(fego.Event{Kind: fego.PointerMove, X: x * scale, Y: y * scale})
				h.Step()
			}
			hoverX1 := c.rect.X + c.plot.X + c.plot.W*.2
			hoverY := c.rect.Y + c.plot.Y + c.plot.H*.5
			hoverX2 := c.rect.X + c.plot.X + c.plot.W*.8
			fullArea := c.rect.pixels(scale).Dx() * c.rect.pixels(scale).Dy()
			move(hoverX1, hoverY)
			if h.uploaded == 0 || h.uploaded >= fullArea {
				t.Fatalf("chart hover repainted %d pixels out of %d at scale %v", h.uploaded, fullArea, scale)
			}
			checkScrollPixels(t, h)
			h.Click(hoverX1, hoverY)
			checkScrollPixels(t, h)
			move(hoverX2, hoverY)
			if h.uploaded == 0 || h.uploaded >= fullArea {
				t.Fatalf("chart hover move repainted %d pixels out of %d at scale %v", h.uploaded, fullArea, scale)
			}
			checkScrollPixels(t, h)
			move(0, 0)
			checkScrollPixels(t, h)
			h.Close()
		}
	}
	for _, scale := range []float32{1, 1.25, 2} {
		pie := PieChart([]Slice{{Label: "East", Value: 30}, {Label: "West", Value: 50}, {Label: "North", Value: 20}}, nil)
		h := newScrollScreen(View(Column(pie.Fill()).Padding(8)), scale, true)
		move := func(x, y float32) {
			h.Send(fego.Event{Kind: fego.PointerMove, X: x * scale, Y: y * scale})
			h.Step()
		}
		cx, cy := pie.rect.X+pie.rect.W/2, pie.rect.Y+pie.rect.H/2
		move(cx+24, cy-10)
		checkScrollPixels(t, h)
		h.Click(cx+24, cy-10)
		checkScrollPixels(t, h)
		move(cx-24, cy-10)
		checkScrollPixels(t, h)
		move(0, 0)
		checkScrollPixels(t, h)
		h.Close()
	}
}

func TestDialogRelayoutDamage(t *testing.T) {
	for _, scale := range []float32{1, 1.25, 2} {
		background := Text("Background")
		h := newScrollScreen(View(Column(background).Fill()), scale, true)
		extra := Box().Height(45)
		h.Document.ShowDialog(Dialog("Title", Column(Text("Body"), extra)).Width(180))
		h.Step()
		for _, hide := range []bool{true, false} {
			h.uploaded = 0
			extra.Hidden(hide)
			h.Step()
			if h.uploaded == 0 || h.uploaded >= h.Width*h.Height {
				t.Fatalf("dialog edit repainted %d pixels at scale %v", h.uploaded, scale)
			}
			checkScrollPixels(t, h)
		}
		background.SetText("Updated while the dialog was open")
		extra.Hidden(true)
		h.Step()
		checkScrollPixels(t, h)
		h.Close()
	}
}

func TestDialogOpaqueFadeMatchesFullRepaint(t *testing.T) {
	for _, scale := range []float32{1, 1.25, 2} {
		h := newScrollScreen(View(Column(Text("Background")).Fill()), scale, true)
		h.Document.ShowDialog(Dialog("Title", Column(Text("Dialog body")), Button("OK", nil)))
		h.Step()
		checkScrollPixels(t, h)
		h.Document.live.fadeDialogShade(96)
		h.Step()
		checkScrollPixels(t, h)
		h.Close()
	}
}

type lazyAccessHost struct {
	*scrollScreen
	active bool
}

func (h *lazyAccessHost) AccessibilityActive() bool { return h.active }

func TestAccessibilitySkippedUntilActive(t *testing.T) {
	btn := Button("Run", nil)
	doc := View(Column(btn))
	h := &lazyAccessHost{scrollScreen: &scrollScreen{Tester: &Tester{Document: doc, Width: 320, Height: 160, Scale: 1}}}
	doc.Mount(h)
	doc.live.frame(false)
	if h.nodes != nil || !h.Document.live.accessDirty {
		t.Fatalf("accessibility updated while inactive: nodes=%d dirty=%v", len(h.nodes), h.Document.live.accessDirty)
	}
	btn.SetText("Updated")
	h.Step()
	if h.nodes != nil {
		t.Fatal("accessibility rebuilt after update while inactive")
	}
	h.active = true
	h.Send(fego.Event{Kind: fego.AccessQuery})
	if len(h.nodes) == 0 || h.Document.live.accessDirty {
		t.Fatalf("AccessQuery did not populate snapshot: nodes=%d dirty=%v", len(h.nodes), h.Document.live.accessDirty)
	}
	h.Close()
}

func TestEditKeyNavigationDoesNotAllocate(t *testing.T) {
	text := strings.Repeat("alpha beta 中文 gamma\n", 40)
	for _, field := range []*Element{TextInput(strings.TrimSuffix(strings.Repeat("alpha beta 中文 ", 8), " ")), TextArea(text)} {
		tt := NewTester(Column(field), 400, 220)
		v := tt.Document.live
		v.focus(field)
		v.frame(false)
		events := []fego.Event{
			{Kind: fego.KeyDown, Key: "End"},
			{Kind: fego.KeyDown, Key: "Home"},
			{Kind: fego.KeyDown, Key: "ArrowRight"},
			{Kind: fego.KeyDown, Key: "ArrowLeft"},
			{Kind: fego.KeyDown, Key: "ArrowRight", Control: true},
			{Kind: fego.KeyDown, Key: "ArrowLeft", Control: true},
		}
		if n := testing.AllocsPerRun(20, func() {
			for _, ev := range events {
				v.editKey(field, ev)
			}
		}); n != 0 {
			t.Fatalf("editKey navigation allocated %v times", n)
		}
		tt.Close()
	}
}

func TestElementAppendAndValidation(t *testing.T) {
	col := Column()
	for i := range 2000 {
		col.Append(Text(fmt.Sprint(i)))
	}
	if len(col.children) != 2000 || col.children[1999].parent != col || col.children[0].text != "0" {
		t.Fatalf("unexpected children state: len=%d", len(col.children))
	}
	mustPanic := func(fn func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Fatal("expected panic")
			}
		}()
		fn()
	}
	mustPanic(func() { col.Append(col.children[0]) })
	mustPanic(func() { col.Append(col) })
	c := Text("dup")
	mustPanic(func() { Column().Append(c, c) })
}

func TestTextSelectionPartialDamageMatchesFullRepaint(t *testing.T) {
	lines := strings.Repeat("Selectable paragraph with multiple lines 中文.\n", 8)
	for _, scale := range []float32{1, 1.25, 2} {
		lbl := Text(lines).SelectableText()
		h := newScrollScreen(View(Column(lbl).Padding(8)), scale, true)
		fullArea := lbl.rect.pixels(scale).Dx() * lbl.rect.pixels(scale).Dy()
		h.Send(fego.Event{Kind: fego.PointerMove, X: (lbl.rect.X + 10) * scale, Y: (lbl.rect.Y + 8) * scale})
		h.Send(fego.Event{Kind: fego.PointerDown, Button: 1, X: (lbl.rect.X + 10) * scale, Y: (lbl.rect.Y + 8) * scale})
		h.uploaded = 0
		h.Send(fego.Event{Kind: fego.PointerMove, X: (lbl.rect.X + 80) * scale, Y: (lbl.rect.Y + 42) * scale})
		if h.uploaded == 0 || h.uploaded >= fullArea {
			t.Fatalf("selection drag repainted %d pixels out of %d at scale %v", h.uploaded, fullArea, scale)
		}
		checkScrollPixels(t, h)
		h.Send(fego.Event{Kind: fego.PointerUp, Button: 1, X: (lbl.rect.X + 80) * scale, Y: (lbl.rect.Y + 42) * scale})
		checkScrollPixels(t, h)
		h.Close()
	}
}

func TestMultilineTextAreaSingleRowDamageMatchesFullRepaint(t *testing.T) {
	text := "Line one\nLine two\nLine three\nLine four"
	for _, scale := range []float32{1, 1.25, 2} {
		ta := TextArea(text).Width(260).Height(140)
		h := newScrollScreen(View(Column(ta).Padding(8)), scale, true)
		h.Click(ta.rect.X+20, ta.rect.Y+18)
		h.Step()
		fullArea := ta.rect.pixels(scale).Dx() * ta.rect.pixels(scale).Dy()
		h.uploaded = 0
		h.Type("abc")
		if h.uploaded == 0 || h.uploaded >= fullArea {
			t.Fatalf("single-line TextArea edit repainted %d pixels out of %d at scale %v", h.uploaded, fullArea, scale)
		}
		checkScrollPixels(t, h)
		h.Close()
	}
}

func TestVirtualHeightStorage(t *testing.T) {
	const count = 1000000
	for _, tc := range []struct {
		name               string
		first, rows, limit int
	}{
		{"prefix", 0, 16, 10},
		{"sparse", count - 16, 16, 18},
		{"dense", 0, 100000, 80},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var list *VirtualListView
			allocs := testing.AllocsPerRun(5, func() {
				list = VirtualList(VirtualListOptions{Count: count}, func(int) *Element { return Text("") })
				for i := range tc.rows {
					list.measure(tc.first+i, 40+float32(i%7)/4)
				}
			})
			if allocs > float64(tc.limit) {
				t.Fatalf("height index allocated %.0f times, want at most %d", allocs, tc.limit)
			}
			if got, want := len(list.heightPages), (tc.rows+vlistPageSize-1)/vlistPageSize; got != want {
				t.Fatalf("%d allocated pages, want %d", got, want)
			}
			if tc.first == 0 {
				if list.sumCap != len(list.sums) || list.sumPages != nil || list.pageIndex != nil || list.sumCap >= 2*len(list.heightPages) {
					t.Fatalf("dense pages=%d capacity=%d sums=%d map entries=%d", len(list.heightPages), list.sumCap, len(list.sums), len(list.sumPages))
				}
			} else {
				if list.sumCap != 8192 || list.sums != nil || len(list.sumPages) > 14 || len(list.pageIndex) != 1 {
					t.Fatalf("sparse capacity=%d sums=%d map entries=%d", list.sumCap, len(list.sums), len(list.sumPages))
				}
				for p := range list.sumPages {
					if p < 1 || p > list.sumCap {
						t.Fatalf("out-of-bounds ancestor %d", p)
					}
				}
			}
			y := float64(tc.first) * 36
			for i := range tc.rows {
				if got := list.top(tc.first + i); got != y || list.index(float32(y+8)) != tc.first+i {
					t.Fatalf("row %d top=%g want=%g", tc.first+i, got, y)
				}
				y += 40 + float64(i%7)/4
			}
			if list.top(count) != y+float64(count-tc.first-tc.rows)*36 || list.index(float32(list.top(count-1)+8)) != count-1 {
				t.Fatal("measured prefix lost in estimated tail")
			}
			list.Refresh()
			if list.sumCap != 0 || list.sums != nil || list.sumPages != nil || list.heightPages != nil || list.pageIndex != nil || list.sparePages != nil || list.heightCount != 0 {
				t.Fatal("Refresh retained height storage")
			}
		})
	}
}

func TestVirtualHeightGrowthAndTrim(t *testing.T) {
	const count = 1000000
	const estimate = 35.625
	list := VirtualList(VirtualListOptions{Count: 1, EstimatedHeight: estimate}, func(int) *Element { return Text("") })
	heights := map[int]float32{}
	set := func(i int, h float32) {
		list.measure(i, h)
		if h == estimate {
			delete(heights, i)
		} else {
			heights[i] = h
		}
	}
	check := func(rows ...int) {
		t.Helper()
		for _, row := range rows {
			want := float64(row) * estimate
			for i, h := range heights {
				if i < row {
					want += float64(h) - estimate
				}
			}
			if got := list.top(row); got != want || list.index(float32(want+8)) != row {
				t.Fatalf("row %d top=%g want=%g index=%d", row, got, want, list.index(float32(want+8)))
			}
		}
	}
	set(0, math.Nextafter32(36, 37))
	list.SetCount(count, false)
	check(1, 128, 129, 512, 65536, count-1)
	if list.sumCap != 1 {
		t.Fatal("SetCount grew the measured prefix")
	}
	set(count-1, 42.125)
	set(128, 33.5)
	set(127, 37.75)
	set(511, 19.5)
	check(127, 128, 129, 256, 511, 512, 65536, count-1, count)
	list.trimHeights(129)
	delete(heights, count-1)
	delete(heights, 511)
	if list.sumCap != 2 || len(list.sums) != 2 || list.sumPages != nil {
		t.Fatal("trim did not return to compact sums")
	}
	check(0, 127, 128, 129, 512, count-1, count)
	// Fill in reverse order to exercise sparse-to-dense promotion, then
	// remove a displaced page and trim through a partially measured one.
	for block := 600; block >= 2; block-- {
		set(block*vlistPageSize, 40.25)
	}
	if list.sumPages != nil || len(list.sums) != 1024 {
		t.Fatal("sparse sums did not become dense")
	}
	set(3*vlistPageSize, estimate)
	check(129, 384, 385, 512, 513, 65535, 65536, 76801, count)
	list.SetCount(128, false)
	for i := range heights {
		if i >= 128 {
			delete(heights, i)
		}
	}
	if len(list.heightPages) != 1 || cap(list.heightPages) > 4 || list.sumCap != 1 || cap(list.sums) > 4 || list.sparePages != nil {
		t.Fatal("oversized storage after trimming the dense index")
	}
	list.SetCount(count, false)
	set(256, 41.125)
	check(127, 128, 129, 256, 257, 512, count)
	set(count-1, 17)
	set(count-1, estimate)
	if list.sumCap != 4 || list.sumPages != nil {
		t.Fatal("resetting the last high row retained sparse ancestors")
	}
	check(256, 257, 512, count)
}

func TestViewCloseReleasesBuffers(t *testing.T) {
	root := Text("owner")
	h := NewTester(root, 80, 60)
	v := h.Document.live
	v.access = map[uint64]accessTarget{root.id: {element: root}}
	v.accessNodes = []fego.AccessNode{{ID: root.id}}
	v.dirty = []image.Rectangle{v.size}
	v.dialogLines = map[*Element]string{root: "line"}
	v.textSelect = &textSelection{}
	v.canvas = &Painter{dst: v.img}
	v.rowSurface = *v.img
	closed, canceled := false, false
	content := Text("popover")
	v.openPopover(root, content, func() { closed = true })
	v.popupState = popup{owner: root, menu: []MenuEntry{{}}}
	v.popup = &v.popupState
	v.tip = tooltip{target: root, text: "tip", cancel: func() { canceled = true }}
	h.Close()
	if !closed || !canceled || content.view != nil || root.view != nil || h.Document.live != nil {
		t.Fatal("close skipped callbacks or detachment")
	}
	if v.access != nil || v.accessNodes != nil || v.dirty != nil || v.dialogLines != nil || v.textSelect != nil ||
		v.canvas != nil || v.popup != nil || !reflect.ValueOf(v.popupState).IsZero() || !reflect.ValueOf(v.popover).IsZero() ||
		!reflect.ValueOf(v.tip).IsZero() || !reflect.ValueOf(v.rowSurface).IsZero() {
		t.Fatal("closed view retained buffers or overlay state")
	}
}

func TestAccessibilityStorageShrinks(t *testing.T) {
	list := List(256, func(int) string { return "item" }).Fill()
	doc := View(list)
	h := &accessibleHost{Tester: &Tester{Document: doc, Width: 80, Height: 8192, Scale: 1}}
	doc.Mount(h)
	defer h.Close()
	doc.live.frame(false)
	v := doc.live
	old := v.access
	if len(old) < 128 {
		t.Fatalf("only %d initial nodes", len(old))
	}
	list.SetCount(2)
	h.Step()
	if len(v.accessNodes) != 3 || cap(v.accessNodes) > 64 || len(v.access) != 3 || reflect.ValueOf(v.access).Pointer() == reflect.ValueOf(old).Pointer() {
		t.Fatalf("retained accessibility buffers nodes=%d/%d targets=%d", len(v.accessNodes), cap(v.accessNodes), len(v.access))
	}
	if target := v.access[list.id+2]; target.element != list || target.row != 1 || len(h.nodes) != 3 || h.nodes[2].ID != list.id+2 {
		t.Fatal("compaction lost a published row or its action target")
	}
}

func TestInputWrapStorageShrinks(t *testing.T) {
	h := NewTester(Text(""), 160, 80)
	defer h.Close()
	v := h.Document.live
	for _, short := range []string{"a 中文\nb", ""} {
		e := WrappedTextArea("first")
		w := e.inputWrap
		v.inputVisualLines(e, 96, 14)
		e.SetText(strings.Repeat("multi word paragraph\n", 500))
		v.inputVisualLines(e, 96, 14)
		if min(cap(w.scratchLines), cap(w.scratchParas), cap(w.lines), cap(w.paragraphs)) < 500 {
			t.Fatal("large edit did not exercise all wrap buffers")
		}
		e.SetText(short)
		lines := v.inputVisualLines(e, 96, 14)
		if max(cap(w.scratchLines), cap(w.scratchParas), cap(w.lines), cap(w.paragraphs)) > 64 {
			t.Fatalf("oversized buffers after replacing text with %q", short)
		}
		want, paras := v.wrapParagraphText(short, 0, 0, w.width, w.font, w.bold, nil, nil)
		if !reflect.DeepEqual(lines, want) || !reflect.DeepEqual(w.paragraphs, paras) {
			t.Fatal("compaction changed wrap offsets")
		}
	}
}

func TestChildrenSmallListAvoidsMapAllocation(t *testing.T) {
	a, b, c := Text("a"), Text("b"), Text("c")
	box := Column()
	box.Children(a, b, c)
	allocs := testing.AllocsPerRun(100, func() {
		box.Children(a, b, c)
	})
	// Only the child slice copy allocates; no retained map should be created.
	if allocs > 1 {
		t.Fatalf("small Children() allocated %.0f times, want <= 1", allocs)
	}
	// Duplicate detection must still panic for <= 8 children.
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("duplicate child did not panic")
			}
		}()
		Column().Children(Text("x"), a, a)
	}()
}

func TestFormatNumberSmallIntegers(t *testing.T) {
	for i := range 100 {
		want := strconv.FormatFloat(float64(i), 'g', -1, 64)
		if got := formatNumber(float64(i)); got != want {
			t.Fatalf("formatNumber(%d) = %q, want %q", i, got, want)
		}
	}
	negZero := math.Copysign(0, -1)
	if got := formatNumber(negZero); got != strconv.FormatFloat(negZero, 'g', -1, 64) {
		t.Fatalf("formatNumber(-0) = %q", got)
	}
	if allocs := testing.AllocsPerRun(100, func() { _ = formatNumber(42) }); allocs != 0 {
		t.Fatalf("formatNumber(42) allocated %.0f times", allocs)
	}
}

func TestFiniteValueMatchesStdlib(t *testing.T) {
	for _, v := range []float64{0, math.Copysign(0, -1), 1, -1, math.SmallestNonzeroFloat64, math.MaxFloat64, -math.MaxFloat64, math.Inf(1), math.Inf(-1), math.NaN()} {
		want := !math.IsNaN(v) && !math.IsInf(v, 0)
		if got := finiteValue(v); got != want {
			t.Fatalf("finiteValue(%v) = %v, want %v", v, got, want)
		}
	}
}

func TestChartClearReleasesGeometryBuffers(t *testing.T) {
	chart := LineChart(Series{Name: "A", Values: []float64{1, 2, 3, 4}})
	h := NewTester(chart.Element.Fill(), 320, 200)
	defer h.Close()
	if len(chart.traces) == 0 {
		t.Fatal("expected traces to be built")
	}
	chart.SetSeries()
	if chart.traces != nil || chart.barRects != nil || chart.areaPaths != nil {
		t.Fatal("clearing chart series retained geometry slices")
	}
}
