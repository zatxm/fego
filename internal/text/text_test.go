package text

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"io"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"

	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/sfnt"
)

func testSystem(t testing.TB) *System {
	t.Helper()
	s := New()
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	})
	return s
}

func TestMeasureUnicodeAndLines(t *testing.T) {
	s := testSystem(t)
	w, h := s.Measure("Hello, 世界", 16, false)
	if w <= 0 || h < 16 {
		t.Fatalf("label dimensions %v, %v", w, h)
	}
	w1, h1 := s.Measure("café", 16, false)
	w2, h2 := s.Measure("cafe\u0301", 16, false)
	if w1 != w2 || h1 != h2 {
		t.Fatalf("NFC mismatch (%v,%v) (%v,%v)", w1, h1, w2, h2)
	}
	wa, ha := s.Measure("line", 16, false)
	wb, hb := s.Measure("line\r\nline", 16, false)
	if wa != wb || hb != ha*2 {
		t.Fatalf("multiline mismatch (%v,%v) (%v,%v)", wa, ha, wb, hb)
	}
	wt, _ := s.Measure("a\tb", 16, false)
	ws, _ := s.Measure("ab", 16, false)
	if wt <= ws {
		t.Fatal("tab did not advance")
	}
	if w, h := s.Measure("", 16, false); w != 0 || h <= 0 {
		t.Fatalf("empty label dimensions %v,%v", w, h)
	}
	if step := s.LineHeight(16, false); step < 24 {
		t.Fatalf("input line step too short: %v", step)
	}
}

func TestHitRuneOffsetsAndLongLines(t *testing.T) {
	s := testSystem(t)
	for _, text := range []string{"a中😀b", "cafe\u0301", "a\tb"} {
		w, _ := s.Measure(text, 14, false)
		if got := s.Hit(text, 14, false, w+20); got != len([]rune(text)) {
			t.Fatalf("end of %q at %d", text, got)
		}
		if got := s.Hit(text, 14, false, 0); got != 0 {
			t.Fatal("start", got)
		}
	}
	w, _ := s.Measure("A", 14, false)
	before := len(s.layouts)
	if got := s.Hit(strings.Repeat("A", 1<<20), 14, false, w*2.1); got != 2 {
		t.Fatal("long-line hit", got)
	}
	if len(s.layouts) != before {
		t.Fatal("hit testing populated prefix layouts")
	}
}

func TestDrawClipsAndCachesMasks(t *testing.T) {
	s := testSystem(t)
	dst := image.NewRGBA(image.Rect(7, 11, 240, 100))
	white := color.RGBA{255, 255, 255, 255}
	draw.Draw(dst, dst.Bounds(), image.NewUniform(white), image.Point{}, draw.Src)
	clip := image.Rect(30, 20, 160, 65)
	s.Draw(dst, clip, "Hello, 世界", 20, 12, 24, color.RGBA{10, 20, 30, 255}, false)
	changed := 0
	for y := dst.Bounds().Min.Y; y < dst.Bounds().Max.Y; y++ {
		for x := dst.Bounds().Min.X; x < dst.Bounds().Max.X; x++ {
			if dst.RGBAAt(x, y) != white {
				changed++
				if !image.Pt(x, y).In(clip) {
					t.Fatalf("paint escaped clip at %d,%d", x, y)
				}
			}
		}
	}
	if changed < 20 || s.glyphBytes == 0 {
		t.Fatalf("no visible cached text: %d pixels, %d mask bytes", changed, s.glyphBytes)
	}
	before := s.glyphBytes
	s.Draw(dst, clip, "Hello, 世界", 20, 12, 24, color.RGBA{100, 30, 10, 255}, false)
	if s.glyphBytes != before {
		t.Fatal("changing ink regenerated glyph masks")
	}
}

func TestClippedDrawMatchesFullImage(t *testing.T) {
	s := testSystem(t)
	for _, value := range []string{"Italic fj AV 中 café", "\u0301a\ttext\nsecond line", strings.Repeat("abc ", 100)} {
		for _, x := range []float32{-250.5, -20, 12.25, 290} {
			for _, clip := range []image.Rectangle{image.Rect(5, 9, 15, 89), image.Rect(110, 9, 125, 89), image.Rect(5, 22, 125, 31)} {
				full := image.NewRGBA(image.Rect(5, 9, 125, 89))
				part := image.NewRGBA(full.Rect)
				s.Draw(full, full.Rect, value, x, 12.5, 16, color.RGBA{R: 50, A: 200}, false)
				s.Draw(part, clip, value, x, 12.5, 16, color.RGBA{R: 50, A: 200}, false)
				cropped := image.NewRGBA(full.Rect)
				draw.Draw(cropped, clip, full, clip.Min, draw.Src)
				if !bytes.Equal(part.Pix, cropped.Pix) {
					t.Fatalf("clipped label differs x=%v clip=%v text=%q", x, clip, value)
				}
			}
		}
	}
}

func TestChineseSystemFallback(t *testing.T) {
	s := testSystem(t)
	src := s.selectSource('中', false)
	if !s.contains(src, '中') {
		if runtime.GOOS == "android" || runtime.GOOS == "ios" {
			t.Fatal("installed mobile fonts did not resolve Chinese")
		}
		if runtime.GOOS == "darwin" {
			if _, err := os.Stat("/System/Library/Fonts/Hiragino Sans GB.ttc"); err == nil {
				t.Fatal("macOS did not resolve Chinese despite an installed Hiragino Sans GB")
			}
		}
		t.Skip("host has no supported system CJK font; portable fallback still tested")
	}
	if src.file == nil {
		t.Fatal("Chinese should resolve to a real system font")
	}
	for _, bold := range []bool{false, true} {
		for _, r := range "中文控件簡體測試" {
			key := glyphKey{s.selectSource(r, bold), fontSize(18), r}
			g := s.glyph(key)
			if g.index == 0 {
				t.Fatalf("%s is missing %c (bold=%v)", key.source.name, r, bold)
			}
			s.rasterize(key, g)
			if g.mask == nil || len(g.mask.Pix) == 0 {
				t.Fatalf("%c produced no glyph mask", r)
			}
		}
	}
	t.Logf("CJK font: %s", src.name)
}

func TestCacheBudgets(t *testing.T) {
	s := testSystem(t)
	for i := range maxLayouts * 2 {
		s.Measure(fmt.Sprintf("status %d", i), 14, false)
	}
	if len(s.layouts) > maxLayouts || s.layoutBytes > maxLayoutBytes {
		t.Fatalf("layout budget exceeded: %d entries, %d bytes", len(s.layouts), s.layoutBytes)
	}
	for r := rune(0x4e00); r < 0x4e00+maxGlyphs+20; r++ {
		s.Measure(string(r), 16, false)
	}
	if len(s.glyphs) > maxGlyphs || len(s.coverage) > maxGlyphs {
		t.Fatalf("glyph budget exceeded: %d glyphs, %d coverage entries", len(s.glyphs), len(s.coverage))
	}
	for size := float32(1); size < maxFaces+5; size++ {
		s.Measure("M", size, false)
	}
	if len(s.faces) > maxFaces {
		t.Fatalf("face budget exceeded: %d", len(s.faces))
	}
	dst := image.NewRGBA(image.Rect(0, 0, 700, 800))
	for r := rune('!'); r <= '~'; r++ {
		s.Draw(dst, dst.Bounds(), string(r), 0, 0, 512, color.RGBA{A: 255}, false)
	}
	if s.glyphBytes > maxGlyphBytes {
		t.Fatalf("glyph mask budget exceeded: %d", s.glyphBytes)
	}
	// An oversized string is laid out for this call, never retained in the cache.
	long := strings.Repeat("a", maxLayoutBytes)
	s.Measure(long, 14, false)
	if _, retained := s.layouts[layoutKey{long, fontSize(14), false}]; retained {
		t.Fatal("oversized layout retained")
	}
}

func TestOversizedTextKeepsOnlyVisibleGlyphs(t *testing.T) {
	s := testSystem(t)
	text := strings.Repeat(strings.Repeat("Go café 中文 e\u0301\t", 120)+"\n", 10)
	size := fontSize(14)
	full := s.layout(text, size, false, &glyphViewport{
		left: -math.MaxFloat32, right: math.MaxFloat32,
		top: -math.MaxFloat32, bottom: math.MaxFloat32,
	})
	viewport := glyphViewport{x: -530, y: -54, left: 31, right: 328, top: 3, bottom: 91}
	var want []positioned
	for _, g := range full.glyphs {
		x, y := viewport.x+float32(g.x)/64, viewport.y+float32(g.y)/64
		if x >= viewport.left && x <= viewport.right && y >= viewport.top && y <= viewport.bottom {
			want = append(want, g)
		}
	}
	if len(want) == 0 || len(want) >= len(full.glyphs)/10 {
		t.Fatal("invalid oversized text fixture")
	}
	clipped := s.layout(text, size, false, &viewport)
	metrics := s.layout(text, size, false, nil)
	if !reflect.DeepEqual(clipped.glyphs, want) || len(metrics.glyphs) != 0 || len(s.layouts) != 0 {
		t.Fatal("oversized text retained extra glyphs or changed visible positions")
	}
	for _, result := range []*layout{clipped, metrics} {
		if result.w != full.w || result.h != full.h || result.minX != full.minX || result.maxX != full.maxX {
			t.Fatal("clipping changed text metrics")
		}
	}
}

func TestLayoutCacheReusesOldestStorageWithinBudget(t *testing.T) {
	s := testSystem(t)
	size := fontSize(14)
	for i := range maxLayouts {
		s.layout(fmt.Sprintf("Label %03d", i), size, false, nil)
	}
	first := s.layouts[layoutKey{"Label 000", size, false}]
	if first == nil {
		t.Fatal("unexpected cache eviction before reaching the limit")
	}
	if got := s.layout("Label new", size, false, nil); got != first || got.glyphs[len(got.glyphs)-1].r != 'w' {
		t.Fatal("oldest storage was not reused for the new label")
	}
	for i := range maxLayouts {
		s.layout(fmt.Sprintf("A longer label with a much larger glyph buffer %03d", i), size, false, nil)
		if s.layoutBytes > maxLayoutBytes || len(s.layouts) > maxLayouts {
			t.Fatal("layout exceeded its count or byte budget")
		}
	}
}
func TestGlyphEvictionAcrossQueueWrap(t *testing.T) {
	s := testSystem(t)
	s.glyphHead = maxGlyphs - 1
	a := glyphKey{s.latin(0), fontSize(14), 'A'}
	b, c := a, a
	b.r, c.r = 'B', 'C'
	first := s.glyph(a)
	s.glyph(b)
	third := s.glyph(c)
	if !s.evictOneGlyph(a) || s.glyphs[b] != nil || s.asciiGlyphs['B'] != nil {
		t.Fatal("eviction did not skip the glyph being rasterized")
	}
	if s.glyph(a) != first || !s.evictOneGlyph(c) || s.glyphs[a] != nil {
		t.Fatal("skipped glyph was lost or left out of FIFO order")
	}
	if s.evictOneGlyph(c) || s.glyph(c) != third || len(s.glyphs) != 1 {
		t.Fatal("evicted the last protected glyph")
	}
	s.Measure("中文", 14, false)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if s.glyphOrder != (keyOrder[glyphKey]{}) || s.coverageOrder != (keyOrder[coverageKey]{}) {
		t.Fatal("closed text system retained queue pages")
	}
}

func TestASCIIGlyphCacheInvalidates(t *testing.T) {
	s := testSystem(t)
	key := glyphKey{s.latin(0), fontSize(14), 'A'}
	first := s.glyph(key)
	if s.glyph(key) != first {
		t.Fatal("ASCII glyph was not reused")
	}
	other := key
	other.size = fontSize(23)
	if s.glyph(other) == first || s.glyph(key) != first {
		t.Fatal("font-size change reused the wrong glyph")
	}
	other.source = s.latin(1)
	if s.glyph(other) != s.glyphs[other] {
		t.Fatal("font source differs from the bounded glyph cache")
	}
	for r := rune(128); r < 128+maxGlyphs; r++ {
		s.glyph(glyphKey{key.source, key.size, r})
	}
	if s.asciiGlyphs['A'] != nil || s.glyph(key) == first {
		t.Fatal("glyph-count eviction retained a stale ASCII glyph")
	}
	s.glyphBytes = maxGlyphBytes
	g := s.glyph(key)
	s.rasterize(key, g)
	if s.asciiGlyphs['A'] != nil || s.glyphs[key] != g || s.glyph(key) != g {
		t.Fatal("mask-byte eviction left a stale ASCII glyph")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for _, g := range s.asciiGlyphs {
		if g != nil {
			t.Fatal("closed text system retained a glyph")
		}
	}
}

func TestConcurrentAndClose(t *testing.T) {
	s := New()
	var workers sync.WaitGroup
	for range 4 {
		workers.Go(func() {
			dst := image.NewRGBA(image.Rect(0, 0, 200, 60))
			for range 20 {
				s.Measure("Safe 中文", 16, true)
				s.Draw(dst, dst.Bounds(), "Safe 中文", 0, 0, 16, color.RGBA{A: 255}, true)
			}
		})
	}
	workers.Wait()
	s.Measure("123.45", 16, false)
	files := make([]io.Closer, 0, len(s.sources))
	for _, src := range s.sources {
		files = append(files, src.file)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		switch f := file.(type) {
		case *os.File:
			if _, err := f.Stat(); err == nil {
				t.Fatal("font file left open")
			}
		case interface{ released() bool }:
			if !f.released() {
				t.Fatal("font mapping left in place")
			}
		default:
			t.Fatalf("unexpected font resource %T", file)
		}
	}
	if w, h := s.Measure("closed", 16, false); w != 0 || h != 0 {
		t.Fatalf("closed system measured %v,%v", w, h)
	}
	if s.regular != [2]*source{} || s.cjk != [2]*source{} || s.symbol != nil ||
		!reflect.ValueOf(s.buffer).IsZero() || s.numeric.glyphs != nil {
		t.Fatal("closed system retained font or scratch data")
	}
	for _, glyph := range s.numericGlyphs {
		if glyph != (positioned{}) {
			t.Fatal("closed numeric layout retained glyph data")
		}
	}
}

func TestInvalidCoordinatesAndSizes(t *testing.T) {
	s := testSystem(t)
	dst := image.NewRGBA(image.Rect(0, 0, 20, 20))
	for _, size := range []float32{-1, 0, 513, float32(math.Inf(1)), float32(math.NaN())} {
		if w, h := s.Measure("x", size, false); w != 0 || h != 0 {
			t.Fatalf("invalid size %v yielded %v,%v", size, w, h)
		}
		s.Draw(dst, dst.Bounds(), "x", 0, 0, size, color.RGBA{A: 255}, false)
	}
	for _, x := range []float32{float32(math.Inf(1)), float32(math.NaN()), math.MaxFloat32} {
		s.Draw(dst, dst.Bounds(), "x", x, 0, 16, color.RGBA{A: 255}, false)
	}
	for _, b := range dst.Pix {
		if b != 0 {
			t.Fatal("invalid geometry painted pixels")
		}
	}
}

func TestCachedOperationsDontAllocate(t *testing.T) {
	s := testSystem(t)
	dst := image.NewRGBA(image.Rect(0, 0, 240, 40))
	render := func() {
		s.Measure("Cached 中文", 14, false)
		s.Draw(dst, dst.Bounds(), "Cached 中文", 0, 0, 14, color.RGBA{A: 255}, false)
	}
	render()
	if n := testing.AllocsPerRun(100, render); n != 0 {
		t.Fatalf("cached label allocated %v times", n)
	}
}

func BenchmarkCachedMeasure(b *testing.B) {
	s := testSystem(b)
	s.Measure("Performance 性能", 14, false)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		s.Measure("Performance 性能", 14, false)
	}
}

func TestNumericLayoutsMatchGeneralShaping(t *testing.T) {
	s := testSystem(t)
	for _, text := range []string{"12345", "-123.45", "+1,234.00%", "12:34:56", "2026/11/10", "12345678901234567890123456789012"} {
		for _, bold := range []bool{false, true} {
			for _, size := range []float32{11, 16, 23.5} {
				n := s.layout(text, fontSize(size), bold, nil)
				positions := append([]positioned(nil), n.glyphs...)
				width, height := n.w, n.h
				reference := s.layout("\n"+text, fontSize(size), bold, nil)
				if width != reference.w || height*2 != reference.h || len(positions) != len(reference.glyphs) {
					t.Fatal("numeric metrics differ", text, size, bold)
				}
				for i, p := range reference.glyphs {
					p.y -= height
					if p != positions[i] {
						t.Fatal("numeric glyph differs", text, i)
					}
				}
			}
		}
	}
	values := []string{"123.45", "-987.65", "0.00"}
	img := image.NewRGBA(image.Rect(0, 0, 160, 40))
	render := func() {
		for _, value := range values {
			s.Measure(value, 14, false)
			s.Draw(img, img.Rect, value, 0, 0, 14, color.RGBA{A: 255}, false)
		}
	}
	render()
	if n := testing.AllocsPerRun(100, render); n != 0 {
		t.Fatal("changing numeric text allocated", n)
	}
}

func BenchmarkNumericMeasureDraw(b *testing.B) {
	s := testSystem(b)
	img := image.NewRGBA(image.Rect(0, 0, 80, 24))
	values := []string{"123.45", "-987.65", "0.00"}
	for _, v := range values {
		s.Draw(img, img.Rect, v, 0, 0, 14, color.RGBA{A: 255}, false)
	}
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		v := values[i%len(values)]
		i++
		s.Measure(v, 14, false)
		s.Draw(img, img.Rect, v, 0, 0, 14, color.RGBA{A: 255}, false)
	}
}

func BenchmarkCachedDraw(b *testing.B) {
	s := testSystem(b)
	dst := image.NewRGBA(image.Rect(0, 0, 240, 40))
	s.Draw(dst, dst.Bounds(), "Performance 性能", 0, 0, 14, color.RGBA{A: 255}, false)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		s.Draw(dst, dst.Bounds(), "Performance 性能", 0, 0, 14, color.RGBA{A: 255}, false)
	}
}

func TestGlyphBlendMatchesDrawMask(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 8))
	s := &System{}
	for range 300 {
		ink := color.RGBA{A: uint8(rng.IntN(256))}
		if rng.IntN(3) > 0 {
			ink.A = 255
		}
		ink.R, ink.G, ink.B = uint8(rng.IntN(int(ink.A)+1)), uint8(rng.IntN(int(ink.A)+1)), uint8(rng.IntN(int(ink.A)+1))
		mask := image.NewAlpha(image.Rect(0, 0, 1+rng.IntN(20), 1+rng.IntN(20)))
		for i := range mask.Pix {
			mask.Pix[i] = []uint8{0, 255, uint8(rng.IntN(256))}[rng.IntN(3)]
		}
		want := image.NewRGBA(image.Rect(-3, 2, 30, 30))
		for i := range want.Pix {
			want.Pix[i] = uint8(rng.IntN(256))
		}
		got := image.NewRGBA(want.Rect)
		copy(got.Pix, want.Pix)
		// Draw passes a destination area inside both the image and the glyph mask.
		mp := image.Pt(rng.IntN(mask.Rect.Dx()), rng.IntN(mask.Rect.Dy()))
		min := image.Pt(rng.IntN(5)-3, 2+rng.IntN(5))
		r := image.Rectangle{min, min.Add(mask.Rect.Size().Sub(mp))}
		draw.DrawMask(want, r, image.NewUniform(ink), image.Point{}, mask, mp, draw.Over)
		s.setInk(ink)
		s.drawGlyph(got, r, mask, mp)
		if !bytes.Equal(got.Pix, want.Pix) {
			t.Fatalf("ink %v mask %v r %v mp %v differs", ink, mask.Rect, r, mp)
		}
	}
}

func TestSpritesAdmitRepeatedGlyphsWithinBudget(t *testing.T) {
	s := testSystem(t)
	dst := image.NewRGBA(image.Rect(0, 0, 820, 630))
	ink, paper := color.RGBA{A: 255}, color.RGBA{255, 255, 255, 255}
	paint := func(size float32) {
		draw.Draw(dst, dst.Rect, image.NewUniform(paper), image.Point{}, draw.Src)
		s.DrawOn(dst, dst.Rect, "W", 0, 0, size, ink, false, dst.Rect, paper)
	}
	paint(16)
	if s.spriteBytes != 0 {
		t.Fatal("one-off glyph allocated an RGBA sprite")
	}
	before := bytes.Clone(dst.Pix)
	paint(16)
	if s.spriteBytes == 0 || !bytes.Equal(before, dst.Pix) {
		t.Fatal("cached glyph differs from direct rendering")
	}
	used := s.spriteBytes
	paint(500)
	copy(before, dst.Pix)
	paint(500)
	if s.spriteBytes != used || !bytes.Equal(before, dst.Pix) {
		t.Fatal("oversized glyph evicted small cached sprites or changed pixels")
	}
}

func TestAdjacentLabelsShareBaselineAndLineStep(t *testing.T) {
	for _, s := range []*System{New(), NewMonospace()} {
		t.Cleanup(func() { s.Close() })
		for _, size := range []float32{11 * 96.0 / 72, 18.333, 22, 29.333} {
			q := fontSize(size)
			reference := s.layout("H", q, false, nil)
			base, step := reference.glyphs[0].y, reference.h
			for _, bold := range []bool{false, true} {
				for _, run := range []string{"获", "取", "1", ":", "https", "获取:1", "驗證", "Åg"} {
					label := s.layout(run, q, bold, nil)
					if label.h != step || label.glyphs[0].y != base {
						t.Fatalf("%q at %v bold=%v baseline/height=%d/%d, want %d/%d",
							run, size, bold, label.glyphs[0].y, label.h, base, step)
					}
				}
				lines := s.layout("H\n获取\n5", q, bold, nil)
				if lines.h != 3*step || lines.glyphs[1].y != base+step || lines.glyphs[3].y != base+2*step {
					t.Fatal("fallback text changed the multiline grid")
				}
			}
		}
	}
}

func TestFitWidthMatchesMeasure(t *testing.T) {
	s := testSystem(t)
	cases := []string{
		"AVToWa Hello World",
		"中文与English混排测试字符宽度",
		"cafe\u0301 and resume\u0301",
		"a\tb\tc\td",
		strings.Repeat("word ", 60),
	}
	for _, sample := range cases {
		for _, bold := range []bool{false, true} {
			for _, width := range []float32{0, 12, 35.5, 90, 200, 1000} {
				got := s.FitWidth(sample, 14, bold, width)
				want := 0
				for pos := range sample {
					if pos == 0 {
						continue
					}
					if sample[pos-1] == '\n' {
						break
					}
					if w, _ := s.Measure(sample[:pos], 14, bold); w <= width {
						want = pos
					} else {
						break
					}
				}
				if w, _ := s.Measure(sample, 14, bold); w <= width && !strings.Contains(sample, "\n") {
					want = len(sample)
				}
				if got != want {
					t.Fatalf("FitWidth(%q, width=%g, bold=%v) = %d, want %d", sample, width, bold, got, want)
				}
			}
		}
	}
}

func TestSharedFontRefCount(t *testing.T) {
	s1 := New()
	s2 := New()
	s1.Measure("Hello 世界", 14, false)
	s2.Measure("Hello 世界", 14, false)
	if len(s1.sources) > 0 && len(s2.sources) > 0 {
		if s1.sources[0].font != s2.sources[0].font {
			t.Fatal("shared font cache did not share parsed sfnt.Font")
		}
	}
	if err := s1.Close(); err != nil {
		t.Fatal(err)
	}
	w, h := s2.Measure("Hello 世界", 14, false)
	if w <= 0 || h <= 0 {
		t.Fatal("closing first system broke second system sharing font")
	}
	if err := s2.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSharedNamedFontRefCount(t *testing.T) {
	t.Run("small", func(t *testing.T) { checkSharedNamedFont(t, false) })
	t.Run("large", func(t *testing.T) { checkSharedNamedFont(t, true) })
}

func checkSharedNamedFont(t *testing.T, large bool) {
	path := filepath.Join(t.TempDir(), "font.ttf")
	if err := os.WriteFile(path, goregular.TTF, 0600); err != nil {
		t.Fatal(err)
	}
	// Exercise the mapping path on Unix without requiring a system CJK font.
	if large {
		if err := os.Truncate(path, 3<<20); err != nil {
			t.Fatal(err)
		}
	}
	key := candidate{path: path}
	s1, s2 := testSystem(t), testSystem(t)
	// Core Text may resolve a single-face file using a different name.
	a := s1.openNamedFont(path, "SystemFontAlias")
	b := s2.openCandidates([]candidate{key})
	if a == nil || b == nil || a.font != b.font {
		t.Fatal("named and indexed lookups did not share the parsed face")
	}
	if s2.openNamedFont(path, "SystemFontAlias") != b || len(s2.sources) != 1 {
		t.Fatal("reopening the named font retained another reference")
	}
	if err := s1.Close(); err != nil {
		t.Fatal(err)
	}
	s2.regular[0] = b
	img := image.NewRGBA(image.Rect(0, 0, 120, 40))
	s2.Draw(img, img.Rect, "Still open", 0, 0, 16, color.RGBA{A: 255}, false)
	if s2.glyphBytes == 0 {
		t.Fatal("closing the first System broke glyph rasterization in the second")
	}
	if err := s2.Close(); err != nil {
		t.Fatal(err)
	}
	sharedFontMu.Lock()
	defer sharedFontMu.Unlock()
	if sharedFontCache[key] != nil {
		t.Fatal("closing the last System kept the font cached")
	}
}

func TestNamedFontSelectsCollectionFace(t *testing.T) {
	// A TTC stores table offsets relative to the collection rather than each face.
	ttc := append([]byte("ttcf\x00\x01\x00\x00\x00\x00\x00\x02"), make([]byte, 8)...)
	for i, ttf := range [][]byte{goregular.TTF, gobold.TTF} {
		base := len(ttc)
		binary.BigEndian.PutUint32(ttc[12+4*i:], uint32(base))
		ttc = append(ttc, ttf...)
		for j := range int(binary.BigEndian.Uint16(ttf[4:])) {
			at := base + 12 + 16*j + 8
			binary.BigEndian.PutUint32(ttc[at:], binary.BigEndian.Uint32(ttc[at:])+uint32(base))
		}
	}
	path := filepath.Join(t.TempDir(), "faces.ttc")
	if err := os.WriteFile(path, ttc, 0600); err != nil {
		t.Fatal(err)
	}
	s1, s2 := testSystem(t), testSystem(t)
	regular := s1.openCandidates([]candidate{{path: path, index: 0}})
	bold := s1.openCandidates([]candidate{{path: path, index: 1}})
	if regular == nil || bold == nil {
		t.Fatal("could not load TTC fixtures")
	}
	for _, want := range []*source{regular, bold} {
		name, err := want.font.Name(&s1.buffer, sfnt.NameIDPostScript)
		if err != nil {
			t.Fatal(err)
		}
		if got := s2.openNamedFont(path, name); got == nil || got.font != want.font {
			t.Fatalf("lookup for %q did not return cached face %d", name, want.index)
		}
	}
	if s2.openNamedFont(path, "MissingFace") != nil {
		t.Fatal("a collection lookup accepted a missing face")
	}
}
