// Package text lays out and paints UTF-8 labels using Go font rasterization.
// It supports kerning, Latin and system CJK fallback. Complex-script shaping,
// bidirectional reordering and color emoji are not implemented.
package text

import (
	"errors"
	"image"
	"image/color"
	"image/draw"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
	"golang.org/x/text/unicode/norm"
)

const (
	maxGlyphs      = 4096
	maxGlyphBytes  = 8 << 20
	maxLayouts     = 128
	maxLayoutBytes = 96 << 10
	maxFaces       = 32
)

type source struct {
	font  *sfnt.Font
	file  io.Closer
	name  string
	index int
}

type faceKey struct {
	source *source
	size   fixed.Int26_6
}

type glyphKey struct {
	source *source
	size   fixed.Int26_6
	r      rune
}

type glyph struct {
	mask       *image.Alpha
	advance    fixed.Int26_6
	index      sfnt.GlyphIndex
	rasterized bool
	spriteSeen bool
}

type coverageKey struct {
	r    rune
	bold bool
}

// Small windows use only a few dozen glyphs. Grow the two FIFO queues a
// page at a time without copying keys or preallocating all 4096 slots.
const orderPageSize = 128

type keyOrder[K any] [maxGlyphs / orderPageSize]*[orderPageSize]K

func (order *keyOrder[K]) slot(index int) *K {
	page := &order[index/orderPageSize]
	if *page == nil {
		*page = new([orderPageSize]K)
	}
	return &(*page)[index%orderPageSize]
}

type layoutKey struct {
	text string
	size fixed.Int26_6
	bold bool
}

type positioned struct {
	font uint32 // index into the layout system's regular, CJK or symbol faces
	r    rune
	x, y int64 // 1/64 pixel units; long documents must not overflow 26.6 positions.
}

// Layout positions keep full 64-bit coordinates but no pointer per glyph.
func (s *System) positionFonts() [5]*source {
	return [5]*source{s.regular[0], s.regular[1], s.cjk[0], s.cjk[1], s.symbol}
}

type layout struct {
	glyphs     []positioned
	w, h       int64
	minX, maxX int64
}

// System owns read-only system font handles and bounded reusable caches.
// Its methods may run concurrently; Close releases its font handles.
type System struct {
	mu            sync.Mutex
	closed        bool
	regular       [2]*source
	cjk           [2]*source
	cjkLoaded     [2]bool
	symbol        *source
	symbolLoaded  bool
	sources       []*source
	buffer        sfnt.Buffer
	faces         map[faceKey]font.Face
	faceOrder     [maxFaces]faceKey
	faceHead      int
	glyphs        map[glyphKey]*glyph
	glyphOrder    keyOrder[glyphKey]
	glyphHead     int
	asciiFace     faceKey
	asciiGlyphs   [128]*glyph
	glyphBytes    int
	maskSlab      []byte
	coverage      map[coverageKey]*source
	coverageOrder keyOrder[coverageKey]
	coverageHead  int
	asciiSources  [2][128]*source
	kerns         [512]kernEntry
	layouts       map[layoutKey]*layout
	layoutOrder   [maxLayouts]layoutKey
	layoutHead    int
	layoutBytes   int
	numeric       layout
	numericKey    [32]byte
	numericLength int
	numericSize   fixed.Int26_6
	numericBold   bool
	numericGlyphs [32]positioned
	clippedGlyphs []positioned
	ink           color.RGBA
	inkTerms      [4]uint32
	blend         [256]glyphBlend
	blendEpoch    uint32
	sprites       map[spriteKey][]byte
	spriteOrder   []spriteKey
	spriteBytes   int
}

var bundled = sync.OnceValue(func() [2]*sfnt.Font {
	regular, err := sfnt.Parse(goregular.TTF)
	if err != nil {
		panic(err) // The embedded font is a compile-time dependency.
	}
	bold, err := sfnt.Parse(gobold.TTF)
	if err != nil {
		panic(err)
	}
	return [2]*sfnt.Font{regular, bold}
})

// New selects the system's sans-serif fonts. CJK and symbol fonts are opened
// only when a label needs them. The bundled Go fonts work without system fonts.
func New() *System {
	s := &System{
		faces:    make(map[faceKey]font.Face),
		glyphs:   make(map[glyphKey]*glyph),
		coverage: make(map[coverageKey]*source),
		layouts:  make(map[layoutKey]*layout),
	}
	return s
}

// latin opens the system sans-serif font for a weight on first use; parsing
// an unused weight would leave its tables and scratch buffers resident.
func (s *System) latin(weight int) *source {
	if src := s.regular[weight]; src != nil {
		return src
	}
	var src *source
	if systemLatin != nil {
		src = systemLatin(s, weight == 1)
	}
	if src == nil {
		src = s.openCandidates(fontCandidates("latin", weight == 1))
	}
	if src == nil {
		src = &source{font: bundled()[weight], name: "bundled Go"}
	}
	s.regular[weight] = src
	return src
}

// Close releases font files and cached data. Further Measure and Draw calls are no-ops.
func (s *System) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var errs []error
	for _, src := range s.sources {
		if err := src.file.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	s.sources = nil
	s.faces = nil
	clear(s.faceOrder[:])
	s.faceHead = 0
	s.glyphs = nil
	clear(s.glyphOrder[:])
	s.glyphHead = 0
	s.glyphBytes = 0
	s.maskSlab = nil
	s.sprites = nil
	s.spriteOrder = nil
	s.spriteBytes = 0
	clear(s.asciiGlyphs[:])
	s.asciiFace = faceKey{}
	s.layouts = nil
	clear(s.layoutOrder[:])
	s.layoutHead = 0
	s.layoutBytes = 0
	s.coverage = nil
	clear(s.coverageOrder[:])
	s.coverageHead = 0
	s.asciiSources = [2][128]*source{}
	s.kerns = [512]kernEntry{}
	s.regular, s.cjk = [2]*source{}, [2]*source{}
	s.symbol = nil
	s.buffer = sfnt.Buffer{}
	s.numeric = layout{}
	clear(s.numericGlyphs[:])
	s.clippedGlyphs = nil
	s.closed = true
	return errors.Join(errs...)
}

// Measure returns the advance width and line height in device pixels.
// Newlines create new lines. Font sizes outside (0, 512] are not rendered.
func (s *System) Measure(text string, size float32, bold bool) (w, h float32) {
	q := fontSize(size)
	if q == 0 {
		return 0, 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, 0
	}
	l := s.layout(text, q, bold, nil)
	return float32(l.w) / 64, float32(l.h) / 64
}

// EditBounds bounds changed ink in two short single-line values in device
// pixels, including the advance to each possible caret position. Only reuse
// known masks; expensive or complex edits can repaint their normal line box.
func (s *System) EditBounds(before, after string, size float32, trimPrefix bool) (int, int, bool) {
	if len(before) > 32 || len(after) > 32 {
		return 0, 0, false
	}
	q := fontSize(size)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || q == 0 {
		return 0, 0, false
	}
	first := 0
	if trimPrefix {
		// Only skip unchanged ASCII positions. Keep one neighboring glyph
		// for kerning and allow its negative bearing in the damage bounds.
		for first < min(len(before), len(after)) && before[first] < utf8.RuneSelf && before[first] == after[first] {
			first++
		}
		first = max(0, first-1)
	}
	left, right := math.MaxInt, 0
	for _, value := range [...]string{before, after} {
		if value == "" {
			continue
		}
		for _, r := range value {
			// These scripts have no composing prefixes in this range. Other
			// scripts can give a selected prefix different ink and advances.
			if !(r >= ' ' && r <= '~' || r >= 0x4e00 && r <= 0x9fff) {
				return 0, 0, false
			}
		}
		l := s.layout(value, q, false, nil)
		fonts := s.positionFonts()
		for _, p := range l.glyphs[min(first, len(l.glyphs)):] {
			g := s.glyph(glyphKey{fonts[p.font], q, p.r})
			if !g.rasterized {
				return 0, 0, false
			}
			x := int((p.x + 63) >> 6)
			left = min(left, int(p.x>>6))
			right = max(right, x+g.advance.Ceil())
			if g.mask != nil {
				left = min(left, int(p.x>>6)+g.mask.Rect.Min.X)
				right = max(right, x+g.mask.Rect.Max.X)
			}
		}
	}
	if first == 0 || left == math.MaxInt {
		left = 0
	}
	return left, right, true
}

// Hit returns a rune offset at the nearest grapheme boundary of a single line.
// It advances once through the text instead of shaping every growing prefix.
func (s *System) Hit(text string, size float32, bold bool, x float32) int {
	q := fontSize(size)
	if q == 0 || x <= 0 {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0
	}
	var it norm.Iter
	it.InitString(norm.NFC, text)
	position := int64(0)
	offset, byteOffset := 0, 0
	var previous *source
	var previousIndex sfnt.GlyphIndex
	weight := 0
	if bold {
		weight = 1
	}
	for !it.Done() {
		segment := it.Next()
		before := position
		for _, r := range string(segment) {
			if r == '\r' {
				continue
			}
			if r == '\t' {
				space := s.glyph(glyphKey{s.latin(weight), q, ' '}).advance
				if step := int64(space) * 4; step > 0 {
					position = (position/step + 1) * step
				}
				previous = nil
				continue
			}
			src := s.selectSource(r, bold)
			g := s.glyph(glyphKey{src, q, r})
			if previous == src {
				kern, _ := src.font.Kern(&s.buffer, previousIndex, g.index, q, font.HintingFull)
				position += int64(kern)
			}
			position += int64(g.advance)
			previous, previousIndex = src, g.index
		}
		if float64(x)*64 < float64(before+position)/2 {
			return offset
		}
		end := it.Pos()
		offset += utf8.RuneCountInString(text[byteOffset:end])
		byteOffset = end
	}
	return offset
}

// FitWidth returns the maximum UTF-8 character boundary byte offset n in text
// (stopping at any newline) such that Measure(text[:n], size, bold) <= maxWidth.
func (s *System) FitWidth(text string, size float32, bold bool, maxWidth float32) int {
	q := fontSize(size)
	if q == 0 || len(text) == 0 || maxWidth <= 0 {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0
	}
	weight := 0
	if bold {
		weight = 1
	}
	if norm.NFC.IsNormalString(text) {
		x := int64(0)
		var previous *source
		var prevIndex sfnt.GlyphIndex
		for pos, r := range text {
			switch r {
			case '\r':
				continue
			case '\n', '\u2028', '\u2029':
				return pos
			case '\t':
				space := s.glyph(glyphKey{s.latin(weight), q, ' '}).advance
				nextX := x
				if step := int64(space) * 4; step > 0 {
					nextX = (x/step + 1) * step
				}
				if float32(nextX)/64 > maxWidth {
					return pos
				}
				x = nextX
				previous = nil
				continue
			}
			src := s.selectSource(r, bold)
			g := s.glyph(glyphKey{src, q, r})
			nextX := x
			if previous == src {
				nextX += int64(s.kern(src, q, prevIndex, g.index))
			}
			nextX += int64(g.advance)
			if float32(nextX)/64 > maxWidth {
				return pos
			}
			x = nextX
			previous, prevIndex = src, g.index
		}
		return len(text)
	}
	var it norm.Iter
	it.InitString(norm.NFC, text)
	x := int64(0)
	byteOffset := 0
	var previous *source
	var prevIndex sfnt.GlyphIndex
	for !it.Done() {
		segment := it.Next()
		nextX := x
		segPrev, segPrevIdx := previous, prevIndex
		for _, r := range string(segment) {
			switch r {
			case '\r':
				continue
			case '\n', '\u2028', '\u2029':
				return byteOffset
			case '\t':
				space := s.glyph(glyphKey{s.latin(weight), q, ' '}).advance
				if step := int64(space) * 4; step > 0 {
					nextX = (nextX/step + 1) * step
				}
				segPrev = nil
				continue
			}
			src := s.selectSource(r, bold)
			g := s.glyph(glyphKey{src, q, r})
			if segPrev == src {
				nextX += int64(s.kern(src, q, segPrevIdx, g.index))
			}
			nextX += int64(g.advance)
			segPrev, segPrevIdx = src, g.index
		}
		if float32(nextX)/64 > maxWidth {
			return byteOffset
		}
		x = nextX
		previous, prevIndex = segPrev, segPrevIdx
		byteOffset = it.Pos()
	}
	return len(text)
}

// LineHeight is the stable baseline step for separately painted input rows.
// It leaves room for common Latin/CJK faces without loading fallback fonts.
func (s *System) LineHeight(size float32, bold bool) float32 {
	_, height := s.Measure("Ag", size, bold)
	if height == 0 {
		return 0
	}
	return max(height, size*1.5)
}

// Draw draws a label with its line box's top-left at x,y. It never writes
// outside clip or dst.Bounds. Glyph masks are cached independently of color.
func (s *System) Draw(dst *image.RGBA, clip image.Rectangle, text string, x, y, size float32, ink color.RGBA, bold bool) {
	s.DrawOn(dst, clip, text, x, y, size, ink, bold, image.Rectangle{}, color.RGBA{})
}

// DrawOn is Draw for text over solid: dst holds exactly the opaque color under
// throughout that rectangle. Glyphs fully inside it, not overlapping earlier
// glyphs of this text, are copied from blended sprites with identical pixels.
func (s *System) DrawOn(dst *image.RGBA, clip image.Rectangle, text string, x, y, size float32, ink color.RGBA, bold bool, solid image.Rectangle, under color.RGBA) {
	s.DrawStyled(dst, clip, text, x, y, size, ink, bold, false, solid, under)
}

// DrawStyled draws oblique spans by shearing cached glyph masks around the baseline.
// This preserves advances and avoids a second glyph cache for Markdown emphasis.
func (s *System) DrawStyled(dst *image.RGBA, clip image.Rectangle, text string, x, y, size float32, ink color.RGBA, bold, italic bool, solid image.Rectangle, under color.RGBA) {
	q := fontSize(size)
	clip = clip.Intersect(dst.Bounds())
	if q == 0 || clip.Empty() || ink.A == 0 || !finite(x) || !finite(y) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	viewport := glyphViewport{
		x: x, y: y,
		left: float32(clip.Min.X) - size*2, right: float32(clip.Max.X) + size*2,
		top: float32(clip.Min.Y) - size*2, bottom: float32(clip.Max.Y) + size*2,
	}
	l := s.layout(text, q, bold, &viewport)
	if x+float32(l.maxX)/64 < viewport.left || x+float32(l.minX)/64 > viewport.right {
		return
	}
	s.setInk(ink)
	solid = solid.Intersect(clip)
	var drawn image.Rectangle
	fonts := s.positionFonts()
	for _, p := range l.glyphs {
		gx := x + float32(p.x)/64
		gy := y + float32(p.y)/64
		// Reject offscreen glyphs before converting unbounded coordinates to int.
		if gx < viewport.left || gx > viewport.right || gy < viewport.top || gy > viewport.bottom {
			continue
		}
		key := glyphKey{fonts[p.font], q, p.r}
		g := s.glyph(key)
		if !g.rasterized {
			s.rasterize(key, g)
		}
		if g.mask == nil {
			continue
		}
		r := g.mask.Rect.Add(image.Pt(int(math.Round(float64(gx))), int(math.Round(float64(gy)))))
		if italic {
			for row := max(r.Min.Y, clip.Min.Y); row < min(r.Max.Y, clip.Max.Y); row++ {
				dx := int(math.Round((float64(gy) - float64(row)) * 0.20))
				band := image.Rect(r.Min.X+dx, row, r.Max.X+dx, row+1).Intersect(clip)
				if !band.Empty() {
					s.drawGlyph(dst, band, g.mask, image.Pt(band.Min.X-dx-r.Min.X, row-r.Min.Y).Add(g.mask.Rect.Min))
				}
			}
			continue
		}
		visible := r.Intersect(clip)
		if visible.Empty() {
			continue
		}
		if r.In(solid) && !r.Overlaps(drawn) {
			s.copySprite(dst, r, g, under)
		} else {
			s.drawGlyph(dst, visible, g.mask, visible.Min.Sub(r.Min).Add(g.mask.Rect.Min))
		}
		drawn = drawn.Union(r)
	}
}

// glyphBlend holds the terms of image/draw's glyph "over" blend that depend
// only on the mask byte for the current ink. Entries are filled on first use
// and invalidated by bumping blendEpoch, so changing ink costs nothing.
type glyphBlend struct{ a, r, g, b, alpha, epoch uint32 }

func (s *System) setInk(ink color.RGBA) {
	if ink == s.ink && s.blendEpoch != 0 {
		return
	}
	s.ink = ink
	sr, sg, sb, sa := ink.RGBA()
	s.inkTerms = [4]uint32{sr, sg, sb, sa}
	if s.blendEpoch++; s.blendEpoch == 0 {
		clear(s.blend[:])
		s.blendEpoch = 1
	}
}

func (s *System) fillBlend(t *glyphBlend, v uint8) {
	const m = 1<<16 - 1
	ma := uint32(v) * 0x101
	sr, sg, sb, sa := s.inkTerms[0], s.inkTerms[1], s.inkTerms[2], s.inkTerms[3]
	*t = glyphBlend{(m - sa*ma/m) * 0x101, sr * ma, sg * ma, sb * ma, sa * ma, s.blendEpoch}
}

// drawGlyph matches draw.DrawMask(dst, r, image.NewUniform(ink), mask, mp,
// draw.Over) byte for byte. Full coverage with opaque ink reduces to the ink.
func (s *System) drawGlyph(dst *image.RGBA, r image.Rectangle, mask *image.Alpha, mp image.Point) {
	const m = 1<<16 - 1
	opaque := s.ink.A == 255
	solid := [4]byte{s.ink.R, s.ink.G, s.ink.B, s.ink.A}
	w := r.Dx()
	i0 := dst.PixOffset(r.Min.X, r.Min.Y)
	mi0 := mask.PixOffset(mp.X, mp.Y)
	for range r.Dy() {
		row := dst.Pix[i0 : i0+4*w : i0+4*w]
		coverage := mask.Pix[mi0 : mi0+w : mi0+w]
		for x, v := range coverage {
			if v == 0 {
				continue
			}
			d := row[4*x : 4*x+4 : 4*x+4]
			if v == 255 && opaque {
				copy(d, solid[:])
				continue
			}
			t := &s.blend[v]
			if t.epoch != s.blendEpoch {
				s.fillBlend(t, v)
			}
			d[0] = uint8((uint32(d[0])*t.a + t.r) / m >> 8)
			d[1] = uint8((uint32(d[1])*t.a + t.g) / m >> 8)
			d[2] = uint8((uint32(d[2])*t.a + t.b) / m >> 8)
			d[3] = uint8((uint32(d[3])*t.a + t.alpha) / m >> 8)
		}
		i0 += dst.Stride
		mi0 += mask.Stride
	}
}

type spriteKey struct {
	glyph      *glyph
	ink, under color.RGBA
}

const maxSpriteBytes = 64 << 10

// copySprite copies the glyph blended over under, blending it once per colors.
func (s *System) copySprite(dst *image.RGBA, r image.Rectangle, g *glyph, under color.RGBA) {
	key := spriteKey{g, s.ink, under}
	w, h := r.Dx(), r.Dy()
	pix := s.sprites[key]
	if pix == nil {
		// One-off glyphs and masks larger than the cache need no RGBA copy.
		if !g.spriteSeen || 4*w*h > maxSpriteBytes {
			g.spriteSeen = true
			s.drawGlyph(dst, r, g.mask, g.mask.Rect.Min)
			return
		}
		pix = make([]byte, 4*w*h)
		bg := [4]byte{under.R, under.G, under.B, under.A}
		for i := 0; i < len(pix); i += 4 {
			copy(pix[i:i+4], bg[:])
		}
		sprite := image.RGBA{Pix: pix, Stride: 4 * w, Rect: image.Rect(0, 0, w, h)}
		s.drawGlyph(&sprite, sprite.Rect, g.mask, g.mask.Rect.Min)
		if s.spriteBytes+len(pix) > maxSpriteBytes {
			s.evictSpritesFor(len(pix))
		}
		if s.sprites == nil {
			s.sprites = make(map[spriteKey][]byte)
		}
		s.sprites[key] = pix
		s.spriteOrder = append(s.spriteOrder, key)
		s.spriteBytes += len(pix)
	}
	at := dst.PixOffset(r.Min.X, r.Min.Y)
	for y := range h {
		copy(dst.Pix[at:at+4*w], pix[4*w*y:4*w*(y+1)])
		at += dst.Stride
	}
}

func (s *System) evictSpritesFor(needed int) {
	kept := 0
	for i, k := range s.spriteOrder {
		if s.spriteBytes+needed <= maxSpriteBytes {
			copy(s.spriteOrder, s.spriteOrder[i:])
			kept = len(s.spriteOrder) - i
			clear(s.spriteOrder[kept:])
			s.spriteOrder = s.spriteOrder[:kept]
			return
		}
		if p, ok := s.sprites[k]; ok {
			s.spriteBytes -= len(p)
			delete(s.sprites, k)
		}
	}
	clear(s.spriteOrder)
	s.spriteOrder = s.spriteOrder[:0]
	s.spriteBytes = 0
}

func (s *System) dropSpritesForGlyph(g *glyph) {
	if !g.spriteSeen || len(s.sprites) == 0 {
		return
	}
	kept := s.spriteOrder[:0]
	for _, k := range s.spriteOrder {
		if k.glyph == g {
			if p, ok := s.sprites[k]; ok {
				s.spriteBytes -= len(p)
				delete(s.sprites, k)
			}
			continue
		}
		kept = append(kept, k)
	}
	clear(s.spriteOrder[len(kept):])
	s.spriteOrder = kept
}

func finite(v float32) bool { return !math.IsNaN(float64(v)) && !math.IsInf(float64(v), 0) }

func fontSize(size float32) fixed.Int26_6 {
	if !finite(size) || size <= 0 || size > 512 {
		return 0
	}
	return max(1, fixed.Int26_6(math.Round(float64(size)*64)))
}

func (s *System) face(key faceKey) font.Face {
	if f := s.faces[key]; f != nil {
		return f
	}
	if len(s.faces) >= maxFaces {
		old := s.faceOrder[s.faceHead]
		delete(s.faces, old)
	}
	f, _ := opentype.NewFace(key.source.font, &opentype.FaceOptions{
		Size: float64(key.size) / 64, DPI: 72, Hinting: font.HintingFull,
	})
	s.faces[key] = f
	s.faceOrder[s.faceHead] = key
	s.faceHead = (s.faceHead + 1) % maxFaces
	return f
}

func (s *System) evictOneGlyph(skip glyphKey) bool {
	if len(s.glyphs) == 0 {
		return false
	}
	head := s.glyphOrder.slot(s.glyphHead)
	next := (s.glyphHead + 1) % maxGlyphs
	if *head == skip {
		// Keep the glyph being rasterized at the front without leaving a hole.
		if len(s.glyphs) == 1 {
			return false
		}
		second := s.glyphOrder.slot(next)
		*head, *second = *second, *head
	}
	k := *head
	*head = glyphKey{}
	s.glyphHead = next
	g := s.glyphs[k]
	delete(s.glyphs, k)
	if g.mask != nil {
		s.glyphBytes -= len(g.mask.Pix)
	}
	if k.r >= 0 && k.r < 128 && s.asciiFace == (faceKey{k.source, k.size}) && s.asciiGlyphs[k.r] == g {
		s.asciiGlyphs[k.r] = nil
	}
	s.dropSpritesForGlyph(g)
	return true
}

func (s *System) glyph(key glyphKey) *glyph {
	// UI labels repeatedly reuse a small alphabet at the same font size.
	ascii := key.r >= 0 && key.r < 128
	if ascii {
		face := faceKey{key.source, key.size}
		if s.asciiFace != face {
			s.asciiFace = face
			clear(s.asciiGlyphs[:])
		}
		if g := s.asciiGlyphs[key.r]; g != nil {
			return g
		}
	}
	if g := s.glyphs[key]; g != nil {
		if ascii {
			s.asciiGlyphs[key.r] = g
		}
		return g
	}
	if len(s.glyphs) >= maxGlyphs {
		s.evictOneGlyph(glyphKey{})
	}
	index, _ := key.source.font.GlyphIndex(&s.buffer, key.r)
	advance, _ := key.source.font.GlyphAdvance(&s.buffer, index, key.size, font.HintingFull)
	g := &glyph{index: index, advance: advance}
	slot := (s.glyphHead + len(s.glyphs)) % maxGlyphs
	*s.glyphOrder.slot(slot) = key
	s.glyphs[key] = g
	if ascii {
		s.asciiGlyphs[key.r] = g
	}
	return g
}

func (s *System) rasterize(key glyphKey, g *glyph) {
	r, mask, at, _, _ := s.face(faceKey{key.source, key.size}).Glyph(fixed.Point26_6{}, key.r)
	g.rasterized = true
	if mask == nil || r.Empty() {
		return
	}
	n := r.Dx() * r.Dy()
	if s.glyphBytes+n > maxGlyphBytes {
		evicted := false
		for s.glyphBytes+n > maxGlyphBytes {
			if !s.evictOneGlyph(key) {
				break
			}
			evicted = true
		}
		if s.glyphBytes+n > maxGlyphBytes {
			// Handles synthetic tests or oversized glyphs exceeding the entire budget.
			s.glyphBytes = 0
		}
		if evicted || s.glyphBytes == 0 {
			clear(s.asciiGlyphs[:])
		}
	}
	if n <= 4096 {
		if len(s.maskSlab) < n {
			// Small labels rarely fill a large slab. Use larger batches for
			// high-DPI glyphs to bound the unused tail of each slab.
			slabSize := 8 << 10
			if n > 1024 {
				slabSize = 32 << 10
			}
			s.maskSlab = make([]byte, slabSize)
		}
		pix := s.maskSlab[:n:n]
		s.maskSlab = s.maskSlab[n:]
		g.mask = &image.Alpha{Pix: pix, Stride: r.Dx(), Rect: r}
	} else {
		g.mask = image.NewAlpha(r)
	}
	draw.Draw(g.mask, g.mask.Bounds(), mask, at, draw.Src)
	if lut := glyphContrast(key.size); lut != nil {
		for i, v := range g.mask.Pix {
			g.mask.Pix[i] = lut[v]
		}
	}
	s.glyphBytes += len(g.mask.Pix)
}

const (
	contrastFullPixels = 16
	contrastNonePixels = 32
	contrastSteps      = 8
	contrastMax        = .4
)

// Unhinted outlines spread small stems over two partially covered pixels and
// read as hazy, especially after compositor scaling. Raising partial coverage
// of small glyphs, as FreeType's stem darkening does, restores stem contrast
// while leaving full and empty pixels unchanged. Large glyphs stay untouched.
var glyphContrastLUTs = func() (luts [contrastSteps][256]uint8) {
	for step := range luts {
		k := contrastMax * float64(step+1) / contrastSteps
		for v := range luts[step] {
			c := float64(v) / 255
			luts[step][v] = uint8(math.Round(255 * (1 - math.Pow(1-c, 1+k))))
		}
	}
	return
}()

func glyphContrast(size fixed.Int26_6) *[256]uint8 {
	px := float64(size) / 64
	if px >= contrastNonePixels {
		return nil
	}
	t := min(1, (contrastNonePixels-px)/(contrastNonePixels-contrastFullPixels))
	step := int(math.Round(t*contrastSteps)) - 1
	if step < 0 {
		return nil
	}
	return &glyphContrastLUTs[step]
}

type glyphViewport struct {
	x, y                     float32
	left, right, top, bottom float32
}

func (s *System) layout(text string, size fixed.Int26_6, bold bool, viewport *glyphViewport) *layout {
	key := layoutKey{text, size, bold}
	if len(text) == s.numericLength && size == s.numericSize && bold == s.numericBold && text == string(s.numericKey[:s.numericLength]) {
		return &s.numeric
	}
	// Numeric labels are never cached; skip hashing them.
	numeric := numericLabel(text)
	if !numeric {
		if l := s.layouts[key]; l != nil {
			return l
		}
	}
	// NFC makes decomposed Latin accents use the same glyph as precomposed text.
	normal := text
	if !numeric && !norm.NFC.IsNormalString(normal) {
		normal = norm.NFC.String(normal)
	}
	weight := 0
	if bold {
		weight = 1
	}
	// Adjacent canvas cells and styled spans may be drawn in separate calls.
	// Their alphabet and weight must not move the baseline or the next row.
	base := s.face(faceKey{s.latin(0), size}).Metrics()
	lineHeight := int64(max(base.Height, base.Ascent+base.Descent))
	var l *layout
	var cache bool
	if numeric {
		s.numeric = layout{glyphs: s.numericGlyphs[:0]}
		l = &s.numeric
	} else {
		l, cache = s.layoutStorage(text, utf8.RuneCountInString(normal))
		if !cache {
			l = &layout{}
			if viewport != nil {
				// Keep a small scratch buffer; larger visible ranges use temporary storage.
				if s.clippedGlyphs == nil {
					s.clippedGlyphs = make([]positioned, 0, 128)
				}
				l.glyphs = s.clippedGlyphs
			}
		}
	}
	// Oversized text still needs all metrics, but only visible glyphs need placement.
	storeAll := numeric || cache
	x, top := int64(0), int64(0)
	var previous *source
	var slot uint32
	var prevIndex sfnt.GlyphIndex
	baseline := int64(base.Ascent)
	finishLine := func() {
		l.w = max(l.w, x)
		top += lineHeight
		baseline = top + int64(base.Ascent)
		x = 0
		previous = nil
	}
	for _, r := range normal {
		switch r {
		case '\r':
			continue
		case '\n', '\u2028', '\u2029':
			finishLine()
			continue
		case '\t':
			space := s.glyph(glyphKey{s.latin(weight), size, ' '}).advance
			if step := int64(space) * 4; step > 0 {
				x = (x/step + 1) * step
			}
			previous = nil
			continue
		}
		src := s.selectSource(r, bold)
		g := s.glyph(glyphKey{src, size, r})
		if previous == src {
			x += int64(s.kern(src, size, prevIndex, g.index))
		} else {
			switch src {
			case s.regular[weight]:
				slot = uint32(weight)
			case s.cjk[weight]:
				slot = uint32(2 + weight)
			default:
				slot = 4
			}
		}
		keep := storeAll
		if !keep && viewport != nil {
			gx := viewport.x + float32(x)/64
			gy := viewport.y + float32(baseline)/64
			keep = gx >= viewport.left && gx <= viewport.right && gy >= viewport.top && gy <= viewport.bottom
		}
		if keep {
			l.glyphs = append(l.glyphs, positioned{font: slot, r: r, x: x, y: baseline})
		}
		l.minX, l.maxX = min(l.minX, x), max(l.maxX, x)
		x += int64(g.advance)
		previous, prevIndex = src, g.index
	}
	finishLine()
	l.h = top
	if numeric {
		copy(s.numericKey[:], text)
		s.numericLength, s.numericSize, s.numericBold = len(text), size, bold
		return l
	}
	if cache {
		key.text = strings.Clone(text)
		s.layoutOrder[(s.layoutHead+len(s.layouts))%maxLayouts] = key
		s.layouts[key] = l
		s.layoutBytes += layoutSize(text, cap(l.glyphs))
	}
	return l
}

func layoutSize(text string, glyphs int) int {
	return len(text) + glyphs*24 + 96
}

// Evict the oldest labels first. Reuse a victim's glyph storage when it fits
// so scrolling past the cache budget does not free and rebuild the whole cache.
func (s *System) layoutStorage(text string, glyphs int) (*layout, bool) {
	needed := layoutSize(text, glyphs)
	if needed > maxLayoutBytes {
		return nil, false
	}
	var reuse *layout
	for len(s.layouts) >= maxLayouts || s.layoutBytes+needed > maxLayoutBytes {
		key := s.layoutOrder[s.layoutHead]
		old := s.layouts[key]
		delete(s.layouts, key)
		s.layoutOrder[s.layoutHead] = layoutKey{}
		s.layoutHead = (s.layoutHead + 1) % maxLayouts
		capacity := cap(old.glyphs)
		s.layoutBytes -= layoutSize(key.text, capacity)
		if reuse == nil && capacity >= glyphs && capacity <= glyphs+8 {
			reuse = old
		}
	}
	if reuse != nil && s.layoutBytes+layoutSize(text, cap(reuse.glyphs)) <= maxLayoutBytes {
		*reuse = layout{glyphs: reuse.glyphs[:0]}
		return reuse, true
	}
	return &layout{glyphs: make([]positioned, 0, glyphs)}, true
}

// Rapidly changing counters reuse positions without evicting cached UI labels.
func numericLabel(text string) bool {
	if len(text) == 0 || len(text) > 32 {
		return false
	}
	digit := false
	for i := range len(text) {
		c := text[i]
		if c >= '0' && c <= '9' {
			digit = true
			continue
		}
		switch c {
		case '.', ',', '+', '-', ':', '/', '%', ' ':
		default:
			return false
		}
	}
	return digit
}

// kernEntry memoizes one kerning pair in a small direct-mapped cache.
type kernEntry struct {
	source *source
	size   fixed.Int26_6
	a, b   sfnt.GlyphIndex
	value  fixed.Int26_6
}

func (s *System) kern(src *source, size fixed.Int26_6, a, b sfnt.GlyphIndex) fixed.Int26_6 {
	e := &s.kerns[(uint32(a)*2654435761^uint32(b)*40503^uint32(size))%uint32(len(s.kerns))]
	if e.source == src && e.size == size && e.a == a && e.b == b {
		return e.value
	}
	value, _ := src.font.Kern(&s.buffer, a, b, size, font.HintingFull)
	*e = kernEntry{src, size, a, b, value}
	return value
}

func (s *System) selectSource(r rune, bold bool) *source {
	weight := 0
	if bold {
		weight = 1
	}
	if r >= 0 && r < 128 {
		if src := s.asciiSources[weight][r]; src != nil {
			return src
		}
		src := s.resolveSource(r, bold)
		s.asciiSources[weight][r] = src
		return src
	}
	key := coverageKey{r, bold}
	if src := s.coverage[key]; src != nil {
		return src
	}
	src := s.resolveSource(r, bold)
	slot := s.coverageOrder.slot(s.coverageHead)
	if len(s.coverage) >= maxGlyphs {
		delete(s.coverage, *slot)
	}
	*slot = key
	s.coverageHead = (s.coverageHead + 1) % maxGlyphs
	s.coverage[key] = src
	return src
}

func (s *System) resolveSource(r rune, bold bool) *source {
	weight := 0
	if bold {
		weight = 1
	}
	src := s.latin(weight)
	if !s.contains(src, r) {
		if !s.cjkLoaded[weight] {
			s.cjk[weight] = s.openCJK(bold)
			if bold && s.cjk[weight] == nil {
				if !s.cjkLoaded[0] {
					s.cjk[0] = s.openCJK(false)
					s.cjkLoaded[0] = true
				}
				s.cjk[weight] = s.cjk[0]
			}
			s.cjkLoaded[weight] = true
		}
		if s.contains(s.cjk[weight], r) {
			src = s.cjk[weight]
		} else {
			if !s.symbolLoaded {
				s.symbol = s.openCandidates(fontCandidates("symbols", false))
				s.symbolLoaded = true
			}
			if s.contains(s.symbol, r) {
				src = s.symbol
			}
		}
	}
	return src
}

func (s *System) contains(src *source, r rune) bool {
	if src == nil {
		return false
	}
	index, err := src.font.GlyphIndex(&s.buffer, r)
	return err == nil && index != 0
}

type candidate struct {
	path  string
	index int
}

// The last sharedFontRef keeps the file or mapping alive for sfnt. Parsing
// the mapped bytes directly avoids copying large CJK tables into Go buffers.
func openFontCollection(path string) (*sfnt.Collection, io.Closer, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	var collection *sfnt.Collection
	var file io.Closer = f
	if data, mapping := mapFontFile(f); data != nil {
		f.Close()
		file = mapping
		collection, err = sfnt.ParseCollection(data)
	} else {
		collection, err = sfnt.ParseCollectionReaderAt(f)
	}
	if err != nil {
		file.Close()
		return nil, nil, err
	}
	return collection, file, nil
}

type sharedFont struct {
	font       *sfnt.Font
	file       io.Closer
	refs       int
	singleFace bool
}

type sharedFontRef struct {
	key    candidate
	sf     *sharedFont
	closed bool
}

var sharedFontMu sync.Mutex
var sharedFontCache = make(map[candidate]*sharedFont)

// retainFontLocked gives this System at most one reference to a cached face.
func (s *System) retainFontLocked(key candidate, font *sharedFont) *source {
	for _, src := range s.sources {
		if src.name == key.path && src.index == key.index {
			return src
		}
	}
	font.refs++
	src := &source{font: font.font, file: &sharedFontRef{key: key, sf: font}, name: key.path, index: key.index}
	s.sources = append(s.sources, src)
	return src
}

// shareFont registers a newly parsed face or discards it if another System
// opened the same face while we were parsing it.
func (s *System) shareFont(key candidate, parsed *sfnt.Font, file io.Closer, singleFace bool) *source {
	sharedFontMu.Lock()
	cached := sharedFontCache[key]
	if cached == nil {
		cached = &sharedFont{font: parsed, file: file, singleFace: singleFace}
		sharedFontCache[key] = cached
		file = nil
	}
	src := s.retainFontLocked(key, cached)
	sharedFontMu.Unlock()
	if file != nil {
		file.Close()
	}
	return src
}

func (r *sharedFontRef) Close() error {
	sharedFontMu.Lock()
	defer sharedFontMu.Unlock()
	if r.closed {
		return nil
	}
	r.closed = true
	r.sf.refs--
	if r.sf.refs <= 0 {
		delete(sharedFontCache, r.key)
		return r.sf.file.Close()
	}
	return nil
}

func (r *sharedFontRef) released() bool {
	sharedFontMu.Lock()
	defer sharedFontMu.Unlock()
	if !r.closed {
		return false
	}
	if r.sf.refs > 0 {
		return true
	}
	if rel, ok := r.sf.file.(interface{ released() bool }); ok {
		return rel.released()
	}
	return true
}

// Platform lookups resolve installed fonts without assuming their file paths.
var systemLatin, systemCJK func(*System, bool) *source

func (s *System) openCJK(bold bool) *source {
	if systemCJK != nil {
		if src := systemCJK(s, bold); src != nil {
			return src
		}
	}
	src := s.openCandidates(fontCandidates("cjk", bold))
	if runtime.GOOS == "darwin" && !s.contains(src, '中') {
		// Some macOS versions relocate PingFang and ship an STHeiti cmap
		// that sfnt cannot parse. Match the fallback by name, not TTC order.
		name := "HiraginoSansGB-W3"
		if bold {
			name = "HiraginoSansGB-W6"
		}
		return s.openNamedFont("/System/Library/Fonts/Hiragino Sans GB.ttc", name)
	}
	return src
}

func (s *System) openCandidates(candidates []candidate) *source {
	for _, c := range candidates {
		for _, src := range s.sources {
			if src.name == c.path && src.index == c.index {
				return src
			}
		}
		sharedFontMu.Lock()
		if cached := sharedFontCache[c]; cached != nil {
			src := s.retainFontLocked(c, cached)
			sharedFontMu.Unlock()
			return src
		}
		sharedFontMu.Unlock()

		collection, f, err := openFontCollection(c.path)
		if err != nil {
			continue
		}
		if c.index >= collection.NumFonts() {
			f.Close()
			continue
		}
		parsed, err := collection.Font(c.index)
		if err != nil {
			f.Close()
			continue
		}

		return s.shareFont(c, parsed, f, collection.NumFonts() == 1)
	}
	return nil
}

func fontCandidates(kind string, bold bool) []candidate {
	suffix := "Regular"
	if bold {
		suffix = "Bold"
	}
	switch runtime.GOOS {
	case "windows":
		root := os.Getenv("WINDIR")
		if root == "" {
			root = `C:\Windows`
		}
		root = filepath.Join(root, "Fonts")
		switch kind {
		case "latin":
			name := "segoeui.ttf"
			if bold {
				name = "segoeuib.ttf"
			}
			return []candidate{{filepath.Join(root, name), 0}}
		case "cjk":
			name := "msyh.ttc"
			if bold {
				name = "msyhbd.ttc"
			}
			return []candidate{{filepath.Join(root, name), 0}, {filepath.Join(root, "simsun.ttc"), 0}}
		case "symbols":
			return []candidate{{filepath.Join(root, "seguisym.ttf"), 0}}
		}
	case "android":
		switch kind {
		case "latin":
			return []candidate{
				{"/system/fonts/Roboto-" + suffix + ".ttf", 0},
				{"/system/fonts/RobotoStatic-" + suffix + ".ttf", 0},
				{"/system/fonts/Roboto-Regular.ttf", 0},
				{"/system/fonts/RobotoStatic-Regular.ttf", 0},
			}
		case "cjk":
			// Some Android images ship a variable CFF2 sans face which
			// sfnt cannot open, alongside a static, fully usable serif face.
			return []candidate{
				{"/system/fonts/NotoSansCJK-" + suffix + ".ttc", 2},
				{"/system/fonts/NotoSansSC-" + suffix + ".otf", 0},
				{"/system/fonts/NotoSansSC-" + suffix + ".ttf", 0},
				{"/system/fonts/DroidSansFallback.ttf", 0},
				{"/system/fonts/NotoSerifCJK-" + suffix + ".ttc", 2},
			}
		case "symbols":
			return []candidate{{"/system/fonts/NotoSansSymbols-Regular.ttf", 0}}
		}
	case "ios":
		if kind == "cjk" {
			return []candidate{{"/System/Library/Fonts/LanguageSupport/PingFang.ttc", 0}}
		}
	case "darwin":
		switch kind {
		case "latin":
			name := "Arial.ttf"
			if bold {
				name = "Arial Bold.ttf"
			}
			return []candidate{{"/System/Library/Fonts/Supplemental/" + name, 0}}
		case "cjk":
			return []candidate{{"/System/Library/Fonts/PingFang.ttc", 0}, {"/System/Library/Fonts/STHeiti Light.ttc", 0}}
		case "symbols":
			return []candidate{{"/System/Library/Fonts/Apple Symbols.ttf", 0}}
		}
	default:
		switch kind {
		case "latin":
			dejavu := "DejaVuSans.ttf"
			if bold {
				dejavu = "DejaVuSans-Bold.ttf"
			}
			return []candidate{
				{"/usr/share/fonts/truetype/noto/NotoSans-" + suffix + ".ttf", 0},
				{"/usr/share/fonts/noto/NotoSans-" + suffix + ".ttf", 0},
				{"/usr/share/fonts/truetype/dejavu/" + dejavu, 0},
				{"/usr/share/fonts/dejavu-sans-fonts/" + dejavu, 0},
			}
		case "cjk":
			return []candidate{
				{"/usr/share/fonts/opentype/noto/NotoSansCJK-" + suffix + ".ttc", 2},
				{"/usr/share/fonts/noto-cjk/NotoSansCJK-" + suffix + ".ttc", 2},
				{"/usr/share/fonts/google-noto-cjk/NotoSansCJK-" + suffix + ".ttc", 2},
				{"/usr/share/fonts/truetype/wqy/wqy-microhei.ttc", 0},
				{"/usr/share/fonts/truetype/droid/DroidSansFallbackFull.ttf", 0},
			}
		case "symbols":
			return []candidate{{"/usr/share/fonts/truetype/noto/NotoSansSymbols2-Regular.ttf", 0}}
		}
	}
	return nil
}
