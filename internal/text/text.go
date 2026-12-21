// Package text lays out and paints UTF-8 labels using Go font rasterization.
// It supports kerning, Latin and system CJK fallback. Complex-script shaping,
// bidirectional reordering and color emoji are not implemented.
package text

import (
	"encoding/binary"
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
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
	"golang.org/x/image/vector"
	"golang.org/x/text/unicode/norm"
)

const (
	maxGlyphs        = 4096
	maxGlyphBytes    = 8 << 20
	maxLayouts       = 128
	maxLayoutBytes   = 96 << 10
	maxClippedGlyphs = 512
	maxMetrics       = 8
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

type metricsEntry struct {
	size fixed.Int26_6
	base font.Metrics
}

type glyphKey struct {
	source *source
	size   fixed.Int26_6
	r      rune
}

type glyph struct {
	pix        []byte
	minX, minY int16
	maxX, maxY int16
	advance    fixed.Int26_6
	index      sfnt.GlyphIndex
	rasterized bool
	spriteSeen bool
}

func (s *System) glyphBounds(g *glyph) image.Rectangle {
	if g.minX == g.maxX {
		return s.wideBounds[g]
	}
	return image.Rectangle{
		Min: image.Pt(int(g.minX), int(g.minY)),
		Max: image.Pt(int(g.maxX), int(g.maxY)),
	}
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
	font uint8 // index into the layout system's regular, CJK or symbol faces
	r    rune
	x, y int64 // 1/64 pixel units; long documents must not overflow 26.6 positions.
}

// Layout positions keep full 64-bit coordinates but no pointer per glyph.
func (s *System) positionFonts() [5]*source {
	return [5]*source{s.regular[0], s.regular[1], s.cjk[0], s.cjk[1], s.symbol}
}

func (s *System) fontSlot(src *source, weight int) uint8 {
	switch src {
	case s.regular[weight]:
		return uint8(weight)
	case s.cjk[weight]:
		return uint8(2 + weight)
	default:
		return 4
	}
}

type layout struct {
	glyphs     []positioned
	w, h       int64
	minX, maxX int64
	fitWidth   int64 // widest single-line prefix, or -1 when fitting must scan
}

// System owns read-only system font handles and bounded reusable caches.
// Its methods may run concurrently; Close releases its font handles.
type System struct {
	mu            sync.Mutex
	closed        bool
	mono          bool
	regular       [2]*source
	cjk           [2]*source
	cjkLoaded     [2]bool
	symbol        *source
	symbolLoaded  bool
	sources       []*source
	buffer        sfnt.Buffer
	metrics       [maxMetrics]metricsEntry
	rast          vector.Rasterizer
	rastMask      image.Alpha
	glyphs        map[glyphKey]*glyph
	wideBounds    map[*glyph]image.Rectangle // only for extreme custom font coordinates
	glyphOrder    keyOrder[glyphKey]
	glyphHead     int
	asciiFace     faceKey
	asciiGlyphs   [128]*glyph
	glyphBytes    int
	maskSlab      []byte
	coverage      map[coverageKey]*source
	coverageOrder keyOrder[coverageKey]
	coverageHead  int
	asciiSources  [2][128]uint8 // font slot + 1, zero until resolved
	kerns         *[256]kernEntry
	layouts       map[layoutKey]*layout
	layoutOrder   []layoutKey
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
	blendInk      color.RGBA
	blend         *[256]glyphBlend
	blendEpoch    uint32
	sprites       map[spriteKey][]byte
	spriteOrder   []spriteKey
	spriteBytes   int
}

var bundledRegular = sync.OnceValue(func() *sfnt.Font {
	regular, err := sfnt.Parse(goregular.TTF)
	if err != nil {
		panic(err) // The embedded font is a compile-time dependency.
	}
	return regular
})

var bundledBold = sync.OnceValue(func() *sfnt.Font {
	bold, err := sfnt.Parse(gobold.TTF)
	if err != nil {
		panic(err)
	}
	return bold
})

func bundledFont(weight int) *sfnt.Font {
	if weight == 1 {
		return bundledBold()
	}
	return bundledRegular()
}

func bundled() [2]*sfnt.Font {
	return [2]*sfnt.Font{bundledRegular(), bundledBold()}
}

// New selects the system's sans-serif fonts. CJK and symbol fonts are opened
// only when a label needs them. The bundled Go fonts work without system fonts.
func New() *System {
	return &System{}
}

// latin opens the system sans-serif font for a weight on first use; parsing
// an unused weight would leave its tables and scratch buffers resident.
func (s *System) latin(weight int) *source {
	if src := s.regular[weight]; src != nil {
		return src
	}
	var src *source
	if s.mono {
		src = monoFont(weight)
	} else {
		if systemLatin != nil {
			src = systemLatin(s, weight == 1)
		}
		if src == nil {
			src = s.openCandidates(fontCandidates("latin", weight == 1))
		}
		if src == nil {
			src = &source{font: bundledFont(weight), name: "bundled Go"}
		}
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
	s.metrics = [maxMetrics]metricsEntry{}
	s.rast = vector.Rasterizer{}
	s.rastMask = image.Alpha{}
	s.glyphs = nil
	s.wideBounds = nil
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
	s.layoutOrder = nil
	s.layoutHead = 0
	s.layoutBytes = 0
	s.coverage = nil
	clear(s.coverageOrder[:])
	s.coverageHead = 0
	s.asciiSources = [2][128]uint8{}
	s.kerns = nil
	s.regular, s.cjk = [2]*source{}, [2]*source{}
	s.symbol = nil
	s.buffer = sfnt.Buffer{}
	s.numeric = layout{}
	clear(s.numericGlyphs[:])
	s.clippedGlyphs = nil
	s.blend = nil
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
			if g.pix != nil {
				b := s.glyphBounds(g)
				left = min(left, int(p.x>>6)+b.Min.X)
				right = max(right, x+b.Max.X)
			}
		}
	}
	if first == 0 || left == math.MaxInt {
		left = 0
	}
	return left, right, true
}

func isASCII(text string) bool {
	for i := range len(text) {
		if text[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// QuickSpanString avoids the normalization buffer for plain CJK and
// precomposed text. A partial span still needs the full NFC check.
func isNFC(text string) bool {
	return norm.NFC.QuickSpanString(text) == len(text) || norm.NFC.IsNormalString(text)
}

// linePen tracks the same advances and kerning for fitting and hit testing.
type linePen struct {
	x        int64
	previous *source
	index    sfnt.GlyphIndex
	slot     uint8
}

func (s *System) advance(p *linePen, r rune, size fixed.Int26_6, weight int) {
	switch r {
	case '\r':
		return
	case '\t':
		space := s.glyph(glyphKey{s.latin(weight), size, ' '}).advance
		if step := int64(space) * 4; step > 0 {
			p.x = (p.x/step + 1) * step
		}
		p.previous = nil
		return
	}
	src, g := s.selectedGlyph(r, size, weight)
	if p.previous == src {
		p.x += int64(s.kern(src, p.slot, size, p.index, g.index))
	} else {
		p.slot = s.fontSlot(src, weight)
	}
	p.x += int64(g.advance)
	p.previous, p.index = src, g.index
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
	weight := 0
	if bold {
		weight = 1
	}
	var pen linePen
	offset := 0
	// Each ASCII byte is a whole NFC segment unless the next rune can
	// combine with it. Look ahead one byte so early hits stay cheap.
	for offset < len(text) && text[offset] < utf8.RuneSelf {
		if offset+1 < len(text) && text[offset+1] >= utf8.RuneSelf {
			break
		}
		before := pen.x
		s.advance(&pen, rune(text[offset]), q, weight)
		if float64(x)*64 < float64(before+pen.x)/2 {
			return offset
		}
		offset++
	}
	if offset == len(text) {
		return offset
	}
	text = text[offset:]
	var it norm.Iter
	it.InitString(norm.NFC, text)
	byteOffset := 0
	for !it.Done() {
		segment := it.Next()
		before := pen.x
		for _, r := range string(segment) {
			s.advance(&pen, r, q, weight)
		}
		if float64(x)*64 < float64(before+pen.x)/2 {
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
	// Wrapping often measures the same spans at a new width. The widest
	// prefix accounts for negative kerning that can shorten the final span.
	if l := s.layouts[layoutKey{text, q, bold}]; l != nil && l.fitWidth >= 0 && float32(l.fitWidth)/64 <= maxWidth {
		return len(text)
	}
	weight := 0
	if bold {
		weight = 1
	}
	var pen linePen
	if isASCII(text) || isNFC(text) {
		for pos, r := range text {
			switch r {
			case '\n', '\u2028', '\u2029':
				return pos
			}
			s.advance(&pen, r, q, weight)
			if float32(pen.x)/64 > maxWidth {
				return pos
			}
		}
		return len(text)
	}
	var it norm.Iter
	it.InitString(norm.NFC, text)
	byteOffset := 0
	for !it.Done() {
		segment := it.Next()
		for _, r := range string(segment) {
			switch r {
			case '\n', '\u2028', '\u2029':
				return byteOffset
			}
			s.advance(&pen, r, q, weight)
		}
		if float32(pen.x)/64 > maxWidth {
			return byteOffset
		}
		byteOffset = it.Pos()
	}
	return len(text)
}

// LineHeight is the stable baseline step for separately painted input rows.
// It leaves room for common Latin/CJK faces without loading fallback or bold fonts.
func (s *System) LineHeight(size float32, _ bool) float32 {
	q := fontSize(size)
	if q == 0 {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0
	}
	base := s.lineMetrics(q)
	height := float32(max(base.Height, base.Ascent+base.Descent)) / 64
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
		var g *glyph
		if uint32(p.r) < utf8.RuneSelf && s.asciiFace == (faceKey{key.source, q}) {
			g = s.asciiGlyphs[p.r]
		}
		if g == nil {
			g = s.glyph(key)
		}
		if !g.rasterized {
			s.rasterize(key, g)
		}
		if g.pix == nil {
			continue
		}
		r := s.glyphBounds(g).Add(image.Pt(int(math.Round(float64(gx))), int(math.Round(float64(gy)))))
		if italic {
			for row := max(r.Min.Y, clip.Min.Y); row < min(r.Max.Y, clip.Max.Y); row++ {
				dx := int(math.Round((float64(gy) - float64(row)) * 0.20))
				band := image.Rect(r.Min.X+dx, row, r.Max.X+dx, row+1).Intersect(clip)
				if !band.Empty() {
					s.drawGlyph(dst, band, g.pix, r.Dx(), image.Pt(band.Min.X-dx-r.Min.X, row-r.Min.Y))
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
			s.drawGlyph(dst, visible, g.pix, r.Dx(), visible.Min.Sub(r.Min))
		}
		drawn = drawn.Union(r)
	}
}

// glyphBlend caches the terms of image/draw's glyph "over" blend for one
// mask byte and the most recent translucent ink. Opaque draws leave it intact.
type glyphBlend struct{ a, r, g, b, alpha, epoch uint32 }

func (s *System) setInk(ink color.RGBA) {
	s.ink = ink
	if ink.A == 255 || ink == s.blendInk && s.blendEpoch != 0 {
		return
	}
	s.blendInk = ink
	if s.blendEpoch++; s.blendEpoch == 0 {
		if s.blend != nil {
			clear(s.blend[:])
		}
		s.blendEpoch = 1
	}
}

func (s *System) fillBlend(t *glyphBlend, v uint8) {
	const m = 1<<16 - 1
	ink := s.blendInk
	// Both the mask and the source channels expand from 8 to 16 bits.
	ma := uint32(v) * 0x101 * 0x101
	alpha := uint32(ink.A) * ma
	// Include blendChannel's +1 in the cached source terms.
	*t = glyphBlend{
		a: (m - alpha/m) * 0x101, alpha: alpha + 1, epoch: s.blendEpoch,
		r: uint32(ink.R)*ma + 1, g: uint32(ink.G)*ma + 1, b: uint32(ink.B)*ma + 1,
	}
}

// blendChannel returns uint8(n / 65535 >> 8) for x = n + 1.
// At each threshold n = k*65535*256 (1 <= k <= 256), x>>16 is
// k*256-1, so the sum reaches k<<24 exactly, wrapping at k = 256.
func blendChannel(x uint32) uint8 {
	return uint8((x + (x >> 16)) >> 24)
}

func rgba32(c color.RGBA) uint32 {
	return uint32(c.R) | uint32(c.G)<<8 | uint32(c.B)<<16 | uint32(c.A)<<24
}

const channelMask uint64 = 0x00ff00ff00ff00ff

// Spread the RGBA bytes into four 16-bit lanes (R, B, G, A).
func spreadRGBA(p uint32) uint64 {
	return (uint64(p) | uint64(p)<<24) & channelMask
}

func blendOpaque(dst uint32, src uint64, v byte) uint32 {
	// For opaque ink, draw.DrawMask yields floor(n*257/(255*256)) per
	// channel, including destination alpha, where n = d*(255-v) + c*v.
	// This equals floor((n + floor(n/256))/255). No lane can overflow:
	// n <= 65025, and after the first addition it is at most 65279.
	n := spreadRGBA(dst)*uint64(255-v) + src*uint64(v)
	n += (n >> 8) & channelMask
	// Exact division by 255: (x + 1 + (x >> 8)) >> 8 for x <= 65279.
	n += 0x0001000100010001 + ((n >> 8) & channelMask)
	n &^= channelMask
	return uint32(n>>8) | uint32(n>>32)
}

// drawGlyph matches draw.DrawMask(dst, r, image.NewUniform(ink), mask, mp,
// draw.Over) byte for byte.
func (s *System) drawGlyph(dst *image.RGBA, r image.Rectangle, pix []byte, stride int, mp image.Point) {
	if s.ink.A != 255 {
		s.drawTranslucentGlyph(dst, r, pix, stride, mp)
		return
	}
	solid := rgba32(s.ink)
	src := spreadRGBA(solid)
	w := r.Dx()
	i0 := dst.PixOffset(r.Min.X, r.Min.Y)
	mi0 := mp.Y*stride + mp.X
	for range r.Dy() {
		row := dst.Pix[i0 : i0+4*w : i0+4*w]
		coverage := pix[mi0 : mi0+w : mi0+w]
		for x, v := range coverage {
			if v == 0 {
				continue
			}
			d := row[4*x : 4*x+4 : 4*x+4]
			if v == 255 {
				binary.LittleEndian.PutUint32(d, solid)
				continue
			}
			binary.LittleEndian.PutUint32(d, blendOpaque(binary.LittleEndian.Uint32(d), src, v))
		}
		i0 += dst.Stride
		mi0 += stride
	}
}

func (s *System) drawTranslucentGlyph(dst *image.RGBA, r image.Rectangle, pix []byte, stride int, mp image.Point) {
	blend, epoch := s.blend, s.blendEpoch
	w := r.Dx()
	i0 := dst.PixOffset(r.Min.X, r.Min.Y)
	mi0 := mp.Y*stride + mp.X
	for range r.Dy() {
		row := dst.Pix[i0 : i0+4*w : i0+4*w]
		coverage := pix[mi0 : mi0+w : mi0+w]
		for x, v := range coverage {
			if v == 0 {
				continue
			}
			d := row[4*x : 4*x+4 : 4*x+4]
			if blend == nil {
				blend = new([256]glyphBlend)
				s.blend = blend
			}
			t := &blend[v]
			if t.epoch != epoch {
				s.fillBlend(t, v)
			}
			a := t.a
			d[0] = blendChannel(uint32(d[0])*a + t.r)
			d[1] = blendChannel(uint32(d[1])*a + t.g)
			d[2] = blendChannel(uint32(d[2])*a + t.b)
			d[3] = blendChannel(uint32(d[3])*a + t.alpha)
		}
		i0 += dst.Stride
		mi0 += stride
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
			s.drawGlyph(dst, r, g.pix, w, image.Point{})
			return
		}
		pix = make([]byte, 4*w*h)
		bg := rgba32(under)
		pair := uint64(bg) | uint64(bg)<<32
		i := 0
		for ; i+8 <= len(pix); i += 8 {
			binary.LittleEndian.PutUint64(pix[i:], pair)
		}
		if i < len(pix) {
			binary.LittleEndian.PutUint32(pix[i:], bg)
		}
		sprite := image.RGBA{Pix: pix, Stride: 4 * w, Rect: image.Rect(0, 0, w, h)}
		s.drawGlyph(&sprite, sprite.Rect, g.pix, w, image.Point{})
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
	if cap(s.spriteOrder) > 64 {
		s.spriteOrder = nil
	} else {
		s.spriteOrder = s.spriteOrder[:0]
	}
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

// All lines share the regular Latin baseline, so only the size varies.
func (s *System) lineMetrics(size fixed.Int26_6) font.Metrics {
	e := &s.metrics[size.Round()%len(s.metrics)]
	if e.size != size {
		src := s.latin(0)
		base, err := src.font.Metrics(&s.buffer, size, font.HintingFull)
		if err != nil {
			base = font.Metrics{}
		}
		*e = metricsEntry{size, base}
	}
	return e.base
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
	delete(s.wideBounds, g)
	s.glyphBytes -= len(g.pix)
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
	index, indexErr := key.source.font.GlyphIndex(&s.buffer, key.r)
	advance, advanceErr := key.source.font.GlyphAdvance(&s.buffer, index, key.size, font.HintingFull)
	g := &glyph{index: index, advance: advance, rasterized: indexErr != nil || advanceErr != nil}
	slot := (s.glyphHead + len(s.glyphs)) % maxGlyphs
	*s.glyphOrder.slot(slot) = key
	if s.glyphs == nil {
		s.glyphs = make(map[glyphKey]*glyph)
	}
	s.glyphs[key] = g
	if ascii {
		s.asciiGlyphs[key.r] = g
	}
	return g
}

// Repeated ASCII runs usually hit both caches for the current Latin face.
func (s *System) selectedGlyph(r rune, size fixed.Int26_6, weight int) (*source, *glyph) {
	if uint32(r) < utf8.RuneSelf && s.asciiSources[weight][r] == uint8(weight+1) {
		src := s.regular[weight]
		if s.asciiFace == (faceKey{src, size}) {
			if g := s.asciiGlyphs[r]; g != nil {
				return src, g
			}
		}
		return src, s.glyph(glyphKey{src, size, r})
	}
	src := s.selectSource(r, weight == 1)
	return src, s.glyph(glyphKey{src, size, r})
}

func (s *System) rasterize(key glyphKey, g *glyph) {
	g.rasterized = true
	segments, err := key.source.font.LoadGlyph(&s.buffer, g.index, key.size, nil)
	if err != nil {
		return
	}
	// Match opentype.Face.Glyph at dot (0, 0). Keep the bias in 26.6
	// until after adding it to each point, including negative bearings.
	b := segments.Bounds()
	minX, minY := b.Min.X.Floor(), b.Min.Y.Floor()
	maxX, maxY := b.Max.X.Ceil(), b.Max.Y.Ceil()
	w, h := maxX-minX, maxY-minY
	if w <= 0 || h <= 0 || w > math.MaxInt/h {
		return
	}
	if minX < math.MinInt16 || minY < math.MinInt16 || maxX > math.MaxInt16 || maxY > math.MaxInt16 {
		// Zero width marks a non-empty glyph whose bounds cannot be packed.
		if s.wideBounds == nil {
			s.wideBounds = make(map[*glyph]image.Rectangle)
		}
		s.wideBounds[g] = image.Rect(minX, minY, maxX, maxY)
	} else {
		g.minX, g.minY = int16(minX), int16(minY)
		g.maxX, g.maxY = int16(maxX), int16(maxY)
	}
	n := w * h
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
	if n <= 1024 {
		if len(s.maskSlab) < n {
			s.maskSlab = make([]byte, 4<<10)
		}
		g.pix = s.maskSlab[:n:n]
		s.maskSlab = s.maskSlab[n:]
	} else {
		g.pix = make([]byte, n)
	}
	biasX, biasY := -fixed.Int26_6(minX<<6), -fixed.Int26_6(minY<<6)
	s.rast.Reset(w, h)
	s.rast.DrawOp = draw.Src
	for _, seg := range segments {
		x := float32(seg.Args[0].X+biasX) / 64
		y := float32(seg.Args[0].Y+biasY) / 64
		switch seg.Op {
		case sfnt.SegmentOpMoveTo:
			s.rast.MoveTo(x, y)
		case sfnt.SegmentOpLineTo:
			s.rast.LineTo(x, y)
		case sfnt.SegmentOpQuadTo:
			s.rast.QuadTo(x, y,
				float32(seg.Args[1].X+biasX)/64, float32(seg.Args[1].Y+biasY)/64)
		case sfnt.SegmentOpCubeTo:
			s.rast.CubeTo(x, y,
				float32(seg.Args[1].X+biasX)/64, float32(seg.Args[1].Y+biasY)/64,
				float32(seg.Args[2].X+biasX)/64, float32(seg.Args[2].Y+biasY)/64)
		}
	}
	// The zero-based bounds select vector's direct alpha output path.
	// Reuse only the image header, leaving ownership of the pixels to g.
	s.rastMask = image.Alpha{Pix: g.pix, Stride: w, Rect: s.rast.Bounds()}
	s.rast.Draw(&s.rastMask, s.rastMask.Rect, image.Opaque, image.Point{})
	s.rastMask.Pix = nil
	if n > 2048 {
		s.rast = vector.Rasterizer{}
	}
	if lut := glyphContrast(key.size); lut != nil {
		for i, v := range g.pix {
			g.pix[i] = lut[v]
		}
	}
	s.glyphBytes += n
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
	ascii := numeric || isASCII(text)
	singleLineNFC := ascii || isNFC(normal)
	if !singleLineNFC {
		normal = norm.NFC.String(normal)
	}
	weight := 0
	if bold {
		weight = 1
	}
	// Adjacent canvas cells and styled spans may be drawn in separate calls.
	// Their alphabet and weight must not move the baseline or the next row.
	base := s.lineMetrics(size)
	lineHeight := int64(max(base.Height, base.Ascent+base.Descent))
	var l *layout
	var cache bool
	if numeric {
		s.numeric = layout{glyphs: s.numericGlyphs[:0]}
		l = &s.numeric
	} else {
		count := len(normal)
		if !ascii {
			count = utf8.RuneCountInString(normal)
		}
		l, cache = s.layoutStorage(text, count)
		if !cache {
			l = &layout{}
			if viewport != nil {
				if s.clippedGlyphs == nil || cap(s.clippedGlyphs) > maxClippedGlyphs {
					s.clippedGlyphs = make([]positioned, 0, 128)
				}
				l.glyphs = s.clippedGlyphs[:0]
			}
		}
	}
	// Oversized text still needs all metrics, but only visible glyphs need placement.
	storeAll := numeric || cache
	var x, top, widestPrefix int64
	var previous *source
	var slot uint8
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
		widestPrefix = max(widestPrefix, x)
		switch r {
		case '\r':
			continue
		case '\n', '\u2028', '\u2029':
			singleLineNFC = false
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
		src, g := s.selectedGlyph(r, size, weight)
		if previous == src {
			x += int64(s.kern(src, slot, size, prevIndex, g.index))
		} else {
			slot = s.fontSlot(src, weight)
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
		if singleLineNFC {
			l.fitWidth = max(widestPrefix, l.w)
		} else {
			l.fitWidth = -1
		}
		key.text = strings.Clone(text)
		tail := (s.layoutHead + len(s.layouts)) % maxLayouts
		if tail == len(s.layoutOrder) {
			order := make([]layoutKey, min(maxLayouts, max(8, 2*tail)))
			copy(order, s.layoutOrder)
			s.layoutOrder = order
		}
		s.layoutOrder[tail] = key
		if s.layouts == nil {
			s.layouts = make(map[layoutKey]*layout)
		}
		s.layouts[key] = l
		s.layoutBytes += layoutSize(text, cap(l.glyphs))
	} else if viewport != nil && cap(l.glyphs) <= maxClippedGlyphs {
		// Reuse modest growth without pinning a huge viewport's backing array.
		s.clippedGlyphs = l.glyphs[:0]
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
	var reuse, victim *layout
	for len(s.layouts) >= maxLayouts || s.layoutBytes+needed > maxLayoutBytes {
		key := s.layoutOrder[s.layoutHead]
		old := s.layouts[key]
		delete(s.layouts, key)
		s.layoutOrder[s.layoutHead] = layoutKey{}
		s.layoutHead = (s.layoutHead + 1) % maxLayouts
		capacity := cap(old.glyphs)
		s.layoutBytes -= layoutSize(key.text, capacity)
		if victim == nil {
			victim = old
		}
		if reuse == nil && capacity >= glyphs && capacity <= max(glyphs+16, glyphs*2) {
			reuse = old
		}
	}
	if reuse != nil && s.layoutBytes+layoutSize(text, cap(reuse.glyphs)) <= maxLayoutBytes {
		*reuse = layout{glyphs: reuse.glyphs[:0]}
		return reuse, true
	}
	if victim != nil {
		*victim = layout{glyphs: make([]positioned, 0, glyphs)}
		return victim, true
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
	slot  uint8
	size  fixed.Int26_6
	a, b  sfnt.GlyphIndex
	value fixed.Int26_6
}

func (s *System) kern(src *source, slot uint8, size fixed.Int26_6, a, b sfnt.GlyphIndex) fixed.Int26_6 {
	if s.kerns == nil {
		s.kerns = new([256]kernEntry)
	}
	hash := uint32(a)*2654435761 ^ uint32(b)*40503 ^ uint32(size) ^ uint32(slot)*97
	e := &s.kerns[hash%uint32(len(s.kerns))]
	if e.slot == slot && e.size == size && e.a == a && e.b == b {
		return e.value
	}
	value, _ := src.font.Kern(&s.buffer, a, b, size, font.HintingFull)
	*e = kernEntry{slot, size, a, b, value}
	return value
}

func (s *System) selectSource(r rune, bold bool) *source {
	weight := 0
	if bold {
		weight = 1
	}
	if r >= 0 && r < 128 {
		if slot := s.asciiSources[weight][r]; slot != 0 {
			return s.positionFonts()[slot-1]
		}
		src := s.resolveSource(r, bold)
		s.asciiSources[weight][r] = s.fontSlot(src, weight) + 1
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
	if s.coverage == nil {
		s.coverage = make(map[coverageKey]*source)
	}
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
