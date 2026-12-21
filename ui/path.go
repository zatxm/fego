package ui

import (
	"encoding/binary"
	"image"
	"image/draw"
	"math"
	"slices"
	"sync"
	"unsafe"

	"golang.org/x/image/vector"
)

type pathCommand struct {
	verb   byte
	points [3]Point
}

// Point is a position in local logical pixels.
type Point struct{ X, Y float32 }

// Path is a reusable sequence of vector contours.
type Path struct {
	commands []pathCommand
	min, max Point
}

func (s *Path) Reset() { s.commands = s.commands[:0] }

func (s *Path) add(verb byte, points ...Point) {
	for _, p := range points {
		if !finiteValue(float64(p.X)) || !finiteValue(float64(p.Y)) || max(absFloat(p.X), absFloat(p.Y)) > 1<<20 {
			return
		}
	}
	if len(s.commands) == 0 {
		if verb != 'M' {
			return
		}
		s.min, s.max = points[0], points[0]
	}
	command := pathCommand{verb: verb}
	copy(command.points[:], points)
	s.commands = append(s.commands, command)
	for _, p := range points {
		s.min.X, s.max.X = min(s.min.X, p.X), max(s.max.X, p.X)
		s.min.Y, s.max.Y = min(s.min.Y, p.Y), max(s.max.Y, p.Y)
	}
}

func (s *Path) MoveTo(x, y float32)         { s.add('M', Point{x, y}) }
func (s *Path) LineTo(x, y float32)         { s.add('L', Point{x, y}) }
func (s *Path) QuadTo(x1, y1, x, y float32) { s.add('Q', Point{x1, y1}, Point{x, y}) }
func (s *Path) CubicTo(x1, y1, x2, y2, x, y float32) {
	s.add('C', Point{x1, y1}, Point{x2, y2}, Point{x, y})
}
func (s *Path) Close() { s.add('Z') }

type fillScratch struct {
	raster vector.Rasterizer
	mask   image.Alpha
}

var fillScratches = sync.Pool{New: func() any { return new(fillScratch) }}

// Both rasterizers draw image.Opaque with draw.Src over the entire mask,
// overwriting even the pixels with zero coverage.
func (fs *fillScratch) resizeMask(r image.Rectangle) {
	n := r.Dx() * r.Dy()
	if cap(fs.mask.Pix) < n {
		fs.mask.Pix = make([]byte, n)
	} else {
		fs.mask.Pix = fs.mask.Pix[:n]
	}
	fs.mask.Stride, fs.mask.Rect = r.Dx(), r
}

func (fs *fillScratch) trim() {
	// The rasterizer also retains one or more 4-byte buffers per pixel.
	if cap(fs.mask.Pix) > 32<<10 {
		*fs = fillScratch{}
	}
}

// FillPath fills the path with the non-zero winding rule.
func (p *Painter) FillPath(s *Path, ink Color) {
	if s == nil || len(s.commands) < 2 || ink.A == 0 {
		return
	}
	x0, y0 := (p.originX+s.min.X)*p.scale, (p.originY+s.min.Y)*p.scale
	x1, y1 := (p.originX+s.max.X)*p.scale, (p.originY+s.max.Y)*p.scale
	dstClip := p.clip.Intersect(p.dst.Bounds())
	if dstClip.Empty() {
		return
	}
	clip := p.dst.Bounds()
	clip.Min.X = int(max(float32(clip.Min.X), float32(math.Floor(float64(x0)))))
	clip.Min.Y = int(max(float32(dstClip.Min.Y), float32(math.Floor(float64(y0)))))
	clip.Max.X = int(min(float32(clip.Max.X), float32(math.Ceil(float64(x1)))))
	clip.Max.Y = int(min(float32(dstClip.Max.Y), float32(math.Ceil(float64(y1)))))
	if clip.Empty() || clip.Max.X <= dstClip.Min.X || clip.Min.X >= dstClip.Max.X {
		return
	}
	fs := fillScratches.Get().(*fillScratch)
	defer func() {
		fs.trim()
		fillScratches.Put(fs)
	}()
	rows := max(1, regionBandBytes/(4*clip.Dx()))
	for y := clip.Min.Y; y < clip.Max.Y; y += rows {
		p.fillPathBand(fs, s, ink, image.Rect(clip.Min.X, y, clip.Max.X, min(clip.Max.Y, y+rows)))
	}
	p.solid = image.Rectangle{}
}

func (p *Painter) fillPathBand(fs *fillScratch, s *Path, ink Color, clip image.Rectangle) {
	raster := &fs.raster
	w, h := clip.Dx(), clip.Dy()
	raster.Reset(w, h)
	raster.DrawOp = draw.Src
	originX, originY := p.originX*p.scale-float32(clip.Min.X), p.originY*p.scale-float32(clip.Min.Y)
	open := false
	for _, cmd := range s.commands {
		a, b, c := cmd.points[0], cmd.points[1], cmd.points[2]
		ax, ay := a.X*p.scale+originX, a.Y*p.scale+originY
		bx, by := b.X*p.scale+originX, b.Y*p.scale+originY
		switch cmd.verb {
		case 'M':
			if open {
				raster.ClosePath()
			}
			raster.MoveTo(ax, ay)
			open = true
		case 'L':
			raster.LineTo(ax, ay)
		case 'Q':
			raster.QuadTo(ax, ay, bx, by)
		case 'C':
			raster.CubeTo(ax, ay, bx, by, c.X*p.scale+originX, c.Y*p.scale+originY)
		case 'Z':
			raster.ClosePath()
			open = false
		}
	}
	if open {
		raster.ClosePath()
	}
	fs.resizeMask(image.Rect(0, 0, w, h))
	raster.Draw(&fs.mask, fs.mask.Rect, image.Opaque, image.Point{})
	p.blendMask(&fs.mask, clip.Min, ink)
}

type strokePoint struct {
	Point
	hint bool // an M/L/Z vertex; flattened curve points are never snapped
}

// strokeScratch holds one stroke's device-space outline: polygons whose
// vertices start at the matching offsets in starts.
type strokeScratch struct {
	points   []strokePoint
	outline  []Point
	starts   []int
	min, max Point
	fillScratch
}

var strokeScratches = sync.Pool{New: func() any { return new(strokeScratch) }}

func (b *strokeScratch) trim() {
	b.fillScratch.trim()
	if cap(b.points) > 4096 {
		b.points = nil
	}
	if cap(b.outline) > 4096 {
		b.outline = nil
	}
	if cap(b.starts) > 4096 {
		b.starts = nil
	}
}

// unitCircle samples the circle at 1/64 turns; discs pick every n-th point.
var unitCircle = func() (c [64]Point) {
	for i := range c {
		s, co := math.Sincos(float64(i) * 2 * math.Pi / float64(len(c)))
		c[i] = Point{float32(co), float32(s)}
	}
	return
}()

const (
	strokeCacheBytes    = 1 << 20
	strokeCachedPixels  = 96 * 96
	strokeOriginSamples = 16 // cached sub-pixel origin positions per axis
)

// Icons repaint the same strokes at the same scale; their coverage masks are
// cached so a repaint only blends pixels.
type strokeKey struct {
	hash         uint64
	width, scale float32
	fx, fy       uint8
}

type strokeMask struct {
	commands []pathCommand
	pix      []byte
	rect     image.Rectangle
	bytes    int
}

var strokeCache struct {
	sync.Mutex
	masks map[strokeKey]*strokeMask
	order []strokeKey
	head  int
	bytes int
}

func pathHash(commands []pathCommand) uint64 {
	h := uint64(14695981039346656037)
	mix := func(v uint32) {
		h ^= uint64(v)
		h *= 1099511628211
	}
	for _, c := range commands {
		mix(uint32(c.verb))
		for _, q := range c.points {
			mix(math.Float32bits(q.X))
			mix(math.Float32bits(q.Y))
		}
	}
	return h
}

// StrokePath draws round joins and caps at the requested width. The stroke is
// filled as one outline, so joins have the same edge coverage as straight runs.
// Horizontal and vertical runs between path vertices are snapped to the device
// pixel grid with a whole pixel width, keeping thin icon strokes crisp.
func (p *Painter) StrokePath(s *Path, width float32, ink Color) {
	if s == nil || width <= 0 || !finiteValue(float64(width)) || ink.A == 0 || len(s.commands) < 2 || p.scale <= 0 {
		return
	}
	pad := width*p.scale/2 + 1
	if p.outsideRows((p.originY+s.min.Y)*p.scale-pad, (p.originY+s.max.Y)*p.scale+pad) {
		return
	}
	// Rasterize relative to the whole device pixel below the origin; only the
	// quantized remainder affects coverage.
	ox, oy := p.originX*p.scale, p.originY*p.scale
	bx, by := math.Floor(float64(ox)), math.Floor(float64(oy))
	qx, qy := math.Round((float64(ox)-bx)*strokeOriginSamples), math.Round((float64(oy)-by)*strokeOriginSamples)
	if qx == strokeOriginSamples {
		bx, qx = bx+1, 0
	}
	if qy == strokeOriginSamples {
		by, qy = by+1, 0
	}
	key := strokeKey{pathHash(s.commands), width, p.scale, uint8(qx), uint8(qy)}
	strokeCache.Lock()
	cached := strokeCache.masks[key]
	strokeCache.Unlock()
	var mask image.Alpha
	if cached != nil && slices.Equal(cached.commands, s.commands) {
		mask = image.Alpha{Pix: cached.pix, Rect: cached.rect, Stride: cached.rect.Dx()}
	} else {
		b := strokeScratches.Get().(*strokeScratch)
		defer func() {
			b.trim()
			strokeScratches.Put(b)
		}()
		r := b.build(s, width, p.scale, Point{float32(qx) / strokeOriginSamples, float32(qy) / strokeOriginSamples})
		if r.Empty() {
			return
		}
		// Draw through the pooled Alpha header. Only the pixels of a cached
		// stroke need separate storage, never shared with the next raster.
		cache := r.Dx()*r.Dy() <= strokeCachedPixels
		reusable := b.mask
		if cache {
			b.mask.Pix = nil
		}
		b.resizeMask(r)
		b.rasterize(&b.mask)
		mask = b.mask
		if cache {
			b.mask = reusable
			entryBytes := len(mask.Pix) + len(s.commands)*int(unsafe.Sizeof(pathCommand{}))
			if entryBytes <= strokeCacheBytes {
				strokeCache.Lock()
				if strokeCache.masks == nil {
					strokeCache.masks = make(map[strokeKey]*strokeMask)
					strokeCache.order = strokeCache.order[:0]
					strokeCache.head = 0
					strokeCache.bytes = 0
				} else if old := strokeCache.masks[key]; old != nil {
					strokeCache.bytes -= old.bytes
				}
				for strokeCache.bytes+entryBytes > strokeCacheBytes && strokeCache.head < len(strokeCache.order) {
					evict := strokeCache.order[strokeCache.head]
					strokeCache.head++
					if old := strokeCache.masks[evict]; old != nil {
						delete(strokeCache.masks, evict)
						strokeCache.bytes -= old.bytes
					}
				}
				if strokeCache.head > 64 && strokeCache.head >= len(strokeCache.order)/2 {
					n := copy(strokeCache.order, strokeCache.order[strokeCache.head:])
					strokeCache.order = strokeCache.order[:n]
					strokeCache.head = 0
				}
				if _, exists := strokeCache.masks[key]; !exists {
					strokeCache.order = append(strokeCache.order, key)
				}
				strokeCache.masks[key] = &strokeMask{slices.Clone(s.commands), mask.Pix, r, entryBytes}
				strokeCache.bytes += entryBytes
				strokeCache.Unlock()
			}
		}
	}
	p.blendMask(&mask, image.Pt(int(bx), int(by)), ink)
}

// blendMask blends ink through mask, whose origin lies at device pixel at.
func (p *Painter) blendMask(mask *image.Alpha, at image.Point, ink Color) {
	r := mask.Rect.Add(at).Intersect(p.clip).Intersect(p.dst.Rect)
	if r.Empty() {
		return
	}
	p.solid = image.Rectangle{}
	solid := uint32(ink.R) | uint32(ink.G)<<8 | uint32(ink.B)<<16 | 0xff000000
	lanes := spreadRGBA(solid)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := p.dst.Pix[p.dst.PixOffset(r.Min.X, y):p.dst.PixOffset(r.Max.X, y)]
		coverage := mask.Pix[mask.PixOffset(r.Min.X-at.X, y-at.Y):][:r.Dx()]
		if ink.A == 255 {
			for x, v := range coverage {
				if v == 0 {
					continue
				}
				if v == 255 {
					binary.LittleEndian.PutUint32(row[4*x:], solid)
				} else {
					blendPacked(row[4*x:4*x+4], lanes, uint64(v))
				}
			}
			continue
		}
		for x, v := range coverage {
			if v == 0 {
				continue
			}
			alpha := (uint32(v)*uint32(ink.A) + 127) / 255
			if alpha != 0 {
				blendPacked(row[4*x:4*x+4], lanes, uint64(alpha))
			}
		}
	}
}

// build flattens s into stroke polygons in device pixels relative to the
// floor of the paint origin, plus frac, and returns their pixel bounds.
func (b *strokeScratch) build(s *Path, width, scale float32, frac Point) image.Rectangle {
	device := float32(math.Round(float64(width * scale)))
	if device < 1 {
		device = width * scale
	}
	// Centers on pixel centers fill a whole column for odd device widths;
	// even widths straddle a pixel edge instead.
	center := int(device)%2 == 1 || device < 1
	half := device / 2
	b.outline, b.starts, b.points = b.outline[:0], b.starts[:0], b.points[:0]
	b.min, b.max = Point{float32(math.Inf(1)), float32(math.Inf(1))}, Point{float32(math.Inf(-1)), float32(math.Inf(-1))}
	toDevice := func(q Point) Point { return Point{q.X*scale + frac.X, q.Y*scale + frac.Y} }
	flush := func(closed bool) {
		b.contour(closed, half, center)
		b.points = b.points[:0]
	}
	var start, last Point
	for _, cmd := range s.commands {
		a, c1, c2 := cmd.points[0], cmd.points[1], cmd.points[2]
		switch cmd.verb {
		case 'M':
			flush(false)
			start, last = a, a
			b.points = append(b.points, strokePoint{toDevice(a), true})
		case 'L':
			last = a
			b.points = append(b.points, strokePoint{toDevice(a), true})
		case 'Z':
			flush(true)
			last = start
			b.points = append(b.points, strokePoint{toDevice(start), true})
		case 'Q', 'C':
			origin := last
			cubic := cmd.verb == 'C'
			length := math.Hypot(float64(a.X-origin.X), float64(a.Y-origin.Y)) + math.Hypot(float64(c1.X-a.X), float64(c1.Y-a.Y))
			end := c1
			if cubic {
				length += math.Hypot(float64(c2.X-c1.X), float64(c2.Y-c1.Y))
				end = c2
			}
			steps := int(min(128, max(4, math.Sqrt(length*float64(scale))*2)))
			for i := 1; i <= steps; i++ {
				t := float32(i) / float32(steps)
				q := lerpPoint(lerpPoint(origin, a, t), lerpPoint(a, c1, t), t)
				if cubic {
					q = lerpPoint(q, lerpPoint(lerpPoint(a, c1, t), lerpPoint(c1, c2, t), t), t)
				}
				b.points = append(b.points, strokePoint{toDevice(q), false})
			}
			last = end
		}
	}
	flush(false)
	if len(b.starts) == 0 {
		return image.Rectangle{}
	}
	return image.Rect(int(math.Floor(float64(b.min.X))), int(math.Floor(float64(b.min.Y))), int(math.Ceil(float64(b.max.X))), int(math.Ceil(float64(b.max.Y))))
}

// rasterize writes the outline's coverage into mask, which spans its bounds.
func (b *strokeScratch) rasterize(mask *image.Alpha) {
	r := mask.Rect
	b.raster.Reset(r.Dx(), r.Dy())
	b.raster.DrawOp = draw.Src
	ox, oy := float32(r.Min.X), float32(r.Min.Y)
	for i, at := range b.starts {
		next := len(b.outline)
		if i+1 < len(b.starts) {
			next = b.starts[i+1]
		}
		poly := b.outline[at:next]
		b.raster.MoveTo(poly[0].X-ox, poly[0].Y-oy)
		for _, q := range poly[1:] {
			b.raster.LineTo(q.X-ox, q.Y-oy)
		}
		b.raster.ClosePath()
	}
	b.raster.Draw(mask, r, image.Opaque, image.Point{})
}

func (b *strokeScratch) polygon(pts ...Point) {
	b.starts = append(b.starts, len(b.outline))
	b.outline = append(b.outline, pts...)
	for _, q := range pts {
		b.min.X, b.max.X = min(b.min.X, q.X), max(b.max.X, q.X)
		b.min.Y, b.max.Y = min(b.min.Y, q.Y), max(b.max.Y, q.Y)
	}
}

// disc appends a positively wound polygon, fine enough that its edge stays
// within 1/16 pixel of the circle.
func (b *strokeScratch) disc(c Point, r float32) {
	step := 8
	if r > 1.5 {
		step = 4
	}
	if r > 4 {
		step = 2
	}
	if r > 12 {
		step = 1
	}
	b.starts = append(b.starts, len(b.outline))
	for i := 0; i < len(unitCircle); i += step {
		u := unitCircle[i]
		b.outline = append(b.outline, Point{c.X + u.X*r, c.Y + u.Y*r})
	}
	b.min.X, b.max.X = min(b.min.X, c.X-r), max(b.max.X, c.X+r)
	b.min.Y, b.max.Y = min(b.min.Y, c.Y-r), max(b.max.Y, c.Y+r)
}

// contour appends one positively wound quad per segment and one disc per cap
// or turning vertex. The rasterizer clamps their summed coverage to one.
func (b *strokeScratch) contour(closed bool, half float32, center bool) {
	pts := b.points
	if len(pts) < 2 {
		return
	}
	n := 1
	for i := 1; i < len(pts); i++ {
		prev := pts[n-1].Point
		if absFloat(pts[i].X-prev.X) < 1e-3 && absFloat(pts[i].Y-prev.Y) < 1e-3 {
			pts[n-1].hint = pts[n-1].hint || pts[i].hint
			continue
		}
		pts[n] = pts[i]
		n++
	}
	pts = pts[:n]
	if closed && n > 2 && absFloat(pts[0].X-pts[n-1].X) < 1e-3 && absFloat(pts[0].Y-pts[n-1].Y) < 1e-3 {
		pts = pts[:n-1]
	}
	if len(pts) == 1 {
		b.disc(pts[0].Point, half)
		return
	}
	closed = closed && len(pts) > 2
	segments := len(pts) - 1
	if closed {
		segments++
	}
	snap := func(d float32) float32 {
		if center {
			return float32(math.Floor(float64(d))) + .5
		}
		return float32(math.Round(float64(d)))
	}
	// Decide every axis snap before moving vertices shared by two runs.
	var snapX, snapY [64]bool
	if len(pts) <= len(snapX) {
		for i := range segments {
			j := (i + 1) % len(pts)
			a, c := &pts[i], &pts[j]
			if !a.hint || !c.hint {
				continue
			}
			if absFloat(a.Y-c.Y) < 1e-2 {
				snapY[i], snapY[j] = true, true
			} else if absFloat(a.X-c.X) < 1e-2 {
				snapX[i], snapX[j] = true, true
			}
		}
		for i := range pts {
			if snapX[i] {
				pts[i].X = snap(pts[i].X)
			}
			if snapY[i] {
				pts[i].Y = snap(pts[i].Y)
			}
		}
	}
	for i := range segments {
		a, c := pts[i].Point, pts[(i+1)%len(pts)].Point
		dx, dy := c.X-a.X, c.Y-a.Y
		length := float32(math.Hypot(float64(dx), float64(dy)))
		if length == 0 {
			continue
		}
		nx, ny := -dy/length*half, dx/length*half
		b.polygon(Point{a.X - nx, a.Y - ny}, Point{c.X - nx, c.Y - ny}, Point{c.X + nx, c.Y + ny}, Point{a.X + nx, a.Y + ny})
	}
	for i, v := range pts {
		if !closed && (i == 0 || i == len(pts)-1) {
			b.disc(v.Point, half)
			continue
		}
		prev, next := pts[(i+len(pts)-1)%len(pts)].Point, pts[(i+1)%len(pts)].Point
		ax, ay, bx, by := v.X-prev.X, v.Y-prev.Y, next.X-v.X, next.Y-v.Y
		dot, la, lb := ax*bx+ay*by, float32(math.Hypot(float64(ax), float64(ay))), float32(math.Hypot(float64(bx), float64(by)))
		// Nearly straight joins leave no visible wedge between the quads.
		if la == 0 || lb == 0 || dot < la*lb*.9986 {
			b.disc(v.Point, half)
		}
	}
}

func lerpPoint(a, b Point, t float32) Point {
	return Point{a.X + (b.X-a.X)*t, a.Y + (b.Y-a.Y)*t}
}

func absFloat(n float32) float32 { return max(n, -n) }
