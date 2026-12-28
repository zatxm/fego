package ui

import (
	"encoding/binary"
	"image"
	"image/color"
	"math"
	"sync"
	"unicode/utf8"

	fonttext "github.com/zatxm/fego/v26/internal/text"
)

// Painter draws in logical pixels, clipped to its widget and the changed region.
type Painter struct {
	dst              *image.RGBA
	clip             image.Rectangle
	scale            float32
	text             *fonttext.System
	mono             **fonttext.System
	theme            Theme
	originX, originY float32
	bounds           Rect
	disabled         bool
	// solid is the latest opaque fill with nothing drawn over it since, so text
	// on it can copy pre-blended glyphs.
	solid      image.Rectangle
	solidColor Color
}

// Bounds is the canvas's local logical rectangle; Theme is its current palette.
func (p *Painter) Bounds() Rect { return p.bounds }
func (p *Painter) Theme() Theme { return p.theme }

// Disabled reports whether the canvas or an ancestor is disabled.
func (p *Painter) Disabled() bool { return p.disabled }

func (p *Painter) fillPixels(r image.Rectangle, c Color) {
	r = r.Intersect(p.clip).Intersect(p.dst.Rect)
	if !r.Empty() {
		p.fillClipped(r, c)
	}
}

// fillClipped requires a non-empty rectangle inside both the clip and dst.
func (p *Painter) fillClipped(r image.Rectangle, c Color) {
	if c.A == 0 {
		return
	}
	if c.A < 255 && r.In(p.solid) {
		// Every covered pixel has the same destination. Blend the color once.
		a := uint32(c.A)
		inv := 255 - a
		base := p.solidColor
		c = RGB(uint8((uint32(c.R)*a+uint32(base.R)*inv+127)/255),
			uint8((uint32(c.G)*a+uint32(base.G)*inv+127)/255),
			uint8((uint32(c.B)*a+uint32(base.B)*inv+127)/255))
	}
	pix := p.dst.Pix
	stride := p.dst.Stride
	off := p.dst.PixOffset(r.Min.X, r.Min.Y)
	w := r.Dx() * 4
	if c.A == 255 {
		if c == p.solidColor && r.In(p.solid) {
			return
		}
		p.solid, p.solidColor = r, c
		ink := uint32(c.R) | uint32(c.G)<<8 | uint32(c.B)<<16 | 0xff000000
		if w == 4 {
			for y := r.Min.Y; y < r.Max.Y; y++ {
				binary.LittleEndian.PutUint32(pix[off:off+4:off+4], ink)
				off += stride
			}
			return
		}
		if w == 8 {
			pair := uint64(ink) | uint64(ink)<<32
			for y := r.Min.Y; y < r.Max.Y; y++ {
				binary.LittleEndian.PutUint64(pix[off:off+8:off+8], pair)
				off += stride
			}
			return
		}
		row := pix[off : off+w : off+w]
		row[0], row[1], row[2], row[3] = c.R, c.G, c.B, 255
		for n := 4; n < len(row); n *= 2 {
			copy(row[n:], row[:n])
		}
		for y := r.Min.Y + 1; y < r.Max.Y; y++ {
			off += stride
			copy(pix[off:off+w], row)
		}
		return
	}
	p.solid = image.Rectangle{}
	// Same per-pixel blend as pixel. A fixed color makes each channel a function
	// of its destination byte, so larger fills look results up instead.
	if w != 4 && r.Dx()*r.Dy() >= 512 {
		a := uint32(c.A)
		inv := 255 - a
		cr, cg, cb := uint32(c.R)*a+127, uint32(c.G)*a+127, uint32(c.B)*a+127
		var lut [4][256]uint8
		for v := range uint32(256) {
			lut[0][v] = uint8((cr + v*inv) / 255)
			lut[1][v] = uint8((cg + v*inv) / 255)
			lut[2][v] = uint8((cb + v*inv) / 255)
			lut[3][v] = uint8(a + (v*inv+127)/255)
		}
		for y := r.Min.Y; y < r.Max.Y; y++ {
			row := pix[off : off+w : off+w]
			for i := 0; i+3 < len(row); i += 4 {
				d := row[i : i+4 : i+4]
				d[0], d[1], d[2], d[3] = lut[0][d[0]], lut[1][d[1]], lut[2][d[2]], lut[3][d[3]]
			}
			off += stride
		}
		return
	}
	const lanes = 0x00ff00ff00ff00ff
	ink := uint32(c.R) | uint32(c.G)<<8 | uint32(c.B)<<16 | 0xff000000
	alpha := uint64(c.A)
	inv64 := 255 - alpha
	inkAlpha := spreadRGBA(ink)*alpha + 0x0080008000800080
	if w == 4 {
		// Vertical borders often cross long runs of the same background.
		d := pix[off : off+4 : off+4]
		prevRaw := binary.LittleEndian.Uint32(d)
		v := inkAlpha + spreadRGBA(prevRaw)*inv64
		v = ((v + ((v >> 8) & lanes)) >> 8) & lanes
		prevOut := uint32(v) | uint32(v>>24)
		binary.LittleEndian.PutUint32(d, prevOut)
		for y := r.Min.Y + 1; y < r.Max.Y; y++ {
			off += stride
			d = pix[off : off+4 : off+4]
			raw := binary.LittleEndian.Uint32(d)
			if raw != prevRaw {
				v := inkAlpha + spreadRGBA(raw)*inv64
				v = ((v + ((v >> 8) & lanes)) >> 8) & lanes
				prevRaw, prevOut = raw, uint32(v)|uint32(v>>24)
			}
			binary.LittleEndian.PutUint32(d, prevOut)
		}
		return
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := pix[off : off+w : off+w]
		for i := 0; i+3 < len(row); i += 4 {
			d := row[i : i+4 : i+4]
			base := spreadRGBA(binary.LittleEndian.Uint32(d))
			v := inkAlpha + base*inv64
			v = ((v + ((v >> 8) & lanes)) >> 8) & lanes
			binary.LittleEndian.PutUint32(d, uint32(v)|uint32(v>>24))
		}
		off += stride
	}
}

// outsideRows conservatively rejects device rows [lo, hi] before rounding;
// paint bands repeat every primitive of a full-width canvas.
func (p *Painter) outsideRows(lo, hi float32) bool {
	return hi < float32(p.clip.Min.Y)-1 || lo > float32(p.clip.Max.Y)+1
}

func (p *Painter) outsideCols(lo, hi float32) bool {
	return hi < float32(p.clip.Min.X)-1 || lo > float32(p.clip.Max.X)+1
}

const maxAlignedCornerRad = 32

var alignedCorners [maxAlignedCornerRad + 1]struct {
	once            sync.Once
	coverage, inset []float32
}

// Most windows use only a few radii. Share one immutable table per used
// radius without allocating tables for all display scales at startup.
func cornerTable(rad int) ([]float32, []float32) {
	table := &alignedCorners[rad]
	table.once.Do(func() {
		data := make([]float32, rad*rad+rad)
		cov, in := data[:rad*rad], data[rad*rad:]
		r := float32(rad)
		for row := range rad {
			dy := r - (float32(row) + .5)
			in[row] = r - float32(math.Sqrt(float64(max(0, r*r-dy*dy))))
			for col := range rad {
				dx := r - (float32(col) + .5)
				cov[row*rad+col] = min(float32(1), max(float32(0), r+.5-float32(math.Sqrt(float64(dx*dx+dy*dy)))))
			}
		}
		table.coverage, table.inset = cov, in
	})
	return table.coverage, table.inset
}

func (p *Painter) pixel(x, y int, c Color) {
	p.solid = image.Rectangle{}
	i := p.dst.PixOffset(x, y)
	blendPixel(p.dst.Pix[i:i+4:i+4], c)
}

func blendPixel(d []byte, c Color) {
	if c.A == 255 {
		d[0], d[1], d[2], d[3] = c.R, c.G, c.B, 255
		return
	}
	ink := uint32(c.R) | uint32(c.G)<<8 | uint32(c.B)<<16 | 0xff000000
	blendPacked(d, spreadRGBA(ink), uint64(c.A))
}

// Separate channels into 16-bit lanes so the four integer blends share a
// multiply. Each rounded numerator fits in its lane, including the correction.
func spreadRGBA(pixel uint32) uint64 {
	const pairs = 0x00ff00ff
	return uint64(pixel&pairs) | uint64((pixel>>8)&pairs)<<32
}

func blendPacked(dst []byte, ink, alpha uint64) {
	const lanes = 0x00ff00ff00ff00ff
	base := spreadRGBA(binary.LittleEndian.Uint32(dst))
	v := ink*alpha + base*(255-alpha) + 0x0080008000800080
	v = ((v + ((v >> 8) & lanes)) >> 8) & lanes
	binary.LittleEndian.PutUint32(dst, uint32(v)|uint32(v>>24))
}
func (p *Painter) Rect(r Rect, c Color) {
	r.X += p.originX
	r.Y += p.originY
	p.fillPixels(r.pixels(p.scale), c)
}
func (p *Painter) roundRectAligned(b image.Rectangle, x0, y0, x1, y1 float32, radInt int, c Color) {
	ix0, ix1, iy0, iy1 := int(x0), int(x1), int(y0), int(y1)
	covTable, insetTable := cornerTable(radInt)
	ink := uint32(c.R) | uint32(c.G)<<8 | uint32(c.B)<<16 | 0xff000000
	lanes := spreadRGBA(ink)
	ca := float32(c.A)
	paintRow := func(y, rowIdx int) {
		inset := insetTable[rowIdx]
		rowCov := covTable[rowIdx*radInt : (rowIdx+1)*radInt]
		lo := max(b.Min.X, int(math.Ceil(float64(x0+inset))))
		hi := min(b.Max.X, int(math.Floor(float64(x1-inset))))
		if lo < hi {
			p.fillClipped(image.Rect(lo, y, hi, y+1), c)
		}
		if leftEnd := min(lo, b.Max.X); b.Min.X < leftEnd {
			p.solid = image.Rectangle{}
			row := p.dst.Pix[p.dst.PixOffset(b.Min.X, y):p.dst.PixOffset(leftEnd, y)]
			for x := b.Min.X; x < leftEnd; x++ {
				if colIdx := x - ix0; colIdx >= 0 && colIdx < radInt {
					if cov := rowCov[colIdx]; cov > 0 {
						a := uint8(ca * cov)
						if a == 255 {
							binary.LittleEndian.PutUint32(row[(x-b.Min.X)*4:], ink)
						} else if a != 0 {
							blendPacked(row[(x-b.Min.X)*4:], lanes, uint64(a))
						}
					}
				}
			}
		}
		if rightStart := max(hi, b.Min.X); rightStart < b.Max.X {
			p.solid = image.Rectangle{}
			row := p.dst.Pix[p.dst.PixOffset(rightStart, y):p.dst.PixOffset(b.Max.X, y)]
			for x := rightStart; x < b.Max.X; x++ {
				if colIdx := ix1 - 1 - x; colIdx >= 0 && colIdx < radInt {
					if cov := rowCov[colIdx]; cov > 0 {
						a := uint8(ca * cov)
						if a == 255 {
							binary.LittleEndian.PutUint32(row[(x-rightStart)*4:], ink)
						} else if a != 0 {
							blendPacked(row[(x-rightStart)*4:], lanes, uint64(a))
						}
					}
				}
			}
		}
	}
	topStart, topEnd := max(b.Min.Y, iy0), min(b.Max.Y, iy0+radInt)
	for y := topStart; y < topEnd; y++ {
		paintRow(y, y-iy0)
	}
	midStart, midEnd := max(b.Min.Y, iy0+radInt), min(b.Max.Y, iy1-radInt)
	if midStart < midEnd {
		p.fillClipped(image.Rect(b.Min.X, midStart, b.Max.X, midEnd), c)
	}
	botStart, botEnd := max(b.Min.Y, iy1-radInt), min(b.Max.Y, iy1)
	for y := botStart; y < botEnd; y++ {
		paintRow(y, iy1-1-y)
	}
}

func (p *Painter) RoundRect(r Rect, radius float32, c Color) {
	r.X += p.originX
	r.Y += p.originY
	x0, y0, x1, y1 := r.X*p.scale, r.Y*p.scale, (r.X+r.W)*p.scale, (r.Y+r.H)*p.scale
	if p.outsideRows(min(y0, y1), max(y0, y1)) || p.outsideCols(min(x0, x1), max(x0, x1)) {
		return
	}
	rad := min(radius*p.scale, (x1-x0)/2, (y1-y0)/2)
	b := r.pixels(p.scale).Intersect(p.clip).Intersect(p.dst.Rect)
	if b.Empty() || c.A == 0 {
		return
	}
	if rad <= 0 {
		p.fillClipped(b, c)
		return
	}
	aligned := x0 == float32(math.Trunc(float64(x0))) && x1 == float32(math.Trunc(float64(x1))) && y0 == float32(math.Trunc(float64(y0))) && y1 == float32(math.Trunc(float64(y1)))
	radInt := int(rad)
	if aligned && rad == float32(radInt) && radInt >= 1 && radInt <= maxAlignedCornerRad {
		p.roundRectAligned(b, x0, y0, x1, y1, radInt, c)
		return
	}
	leftC, rightC := x0+rad, x1-rad
	rad2 := rad * rad
	radHalf := rad + .5
	outer2 := radHalf * radHalf
	inner := max(float32(0), rad-.5)
	inner2 := inner * inner
	ink := uint32(c.R) | uint32(c.G)<<8 | uint32(c.B)<<16 | 0xff000000
	lanes := spreadRGBA(ink)
	ca := float32(c.A)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		py := float32(y) + .5
		dy := max(rad-(py-y0), rad-(y1-py), 0)
		// At fractional scales the straight sides still have identical coverage
		// for every complete interior row. Paint each side as one vertical strip.
		end := y + 1
		if dy == 0 && float32(y) >= y0 {
			end = max(end, min(b.Max.Y, int(math.Floor(float64(y1-max(rad, 1))))))
		}
		inset := float32(0)
		if dy > 0 {
			inset = rad - float32(math.Sqrt(float64(max(0, rad2-dy*dy))))
		}
		lo, hi := max(b.Min.X, int(math.Ceil(float64(x0+inset)))), min(b.Max.X, int(math.Floor(float64(x1-inset))))
		if lo < hi {
			rowColor := c
			rowColor.A = uint8(ca * min(float32(1), max(float32(0), min(py-y0+.5, y1-py+.5))))
			p.fillClipped(image.Rect(lo, y, hi, end), rowColor)
		}
		spans := [2][2]int{{b.Min.X, min(lo, b.Max.X)}, {max(hi, b.Min.X), b.Max.X}}
		for _, span := range spans {
			if span[0] >= span[1] {
				continue
			}
			if end == y+1 {
				p.solid = image.Rectangle{}
				row := p.dst.Pix[p.dst.PixOffset(span[0], y):p.dst.PixOffset(span[1], y)]
				if dy == 0 {
					for x := span[0]; x < span[1]; x++ {
						px := float32(x) + .5
						dx := max(leftC-px, px-rightC, 0)
						cov := min(float32(1), max(float32(0), radHalf-dx))
						if cov > 0 {
							a := uint8(ca * cov)
							if a == 255 {
								binary.LittleEndian.PutUint32(row[(x-span[0])*4:], ink)
							} else if a != 0 {
								blendPacked(row[(x-span[0])*4:], lanes, uint64(a))
							}
						}
					}
				} else {
					dy2 := dy * dy
					for x := span[0]; x < span[1]; x++ {
						px := float32(x) + .5
						dx := max(leftC-px, px-rightC, 0)
						d2 := dx*dx + dy2
						if d2 >= outer2 {
							continue
						}
						cov := float32(1)
						if rad < .5 || d2 > inner2 {
							cov = min(float32(1), max(float32(0), radHalf-float32(math.Sqrt(float64(d2)))))
						}
						if cov > 0 {
							a := uint8(ca * cov)
							if a == 255 {
								binary.LittleEndian.PutUint32(row[(x-span[0])*4:], ink)
							} else if a != 0 {
								blendPacked(row[(x-span[0])*4:], lanes, uint64(a))
							}
						}
					}
				}
			} else {
				for x := span[0]; x < span[1]; x++ {
					px := float32(x) + .5
					dx := max(leftC-px, px-rightC, 0)
					cov := min(float32(1), max(float32(0), radHalf-dx))
					if cov > 0 {
						cc := c
						cc.A = uint8(ca * cov)
						p.fillClipped(image.Rect(x, y, x+1, end), cc)
					}
				}
			}
		}
		y = end - 1
	}
}
func (p *Painter) Circle(x, y, r float32, c Color) {
	p.RoundRect(Rect{x - r, y - r, 2 * r, 2 * r}, r, c)
}
func (p *Painter) Line(x1, y1, x2, y2, width float32, c Color) {
	x1 = (x1 + p.originX) * p.scale
	y1 = (y1 + p.originY) * p.scale
	x2 = (x2 + p.originX) * p.scale
	y2 = (y2 + p.originY) * p.scale
	width *= p.scale
	rad := width/2 + .5
	if c.A == 0 || rad <= 0 {
		return
	}
	dx, dy := x2-x1, y2-y1
	length := float32(dx*dx) + float32(dy*dy)
	// Pixel centers are half a pixel inside the bounds. Leave .01 for
	// rounding, but keep the full padding when float32 loses that precision.
	padding := width
	tightBounds := length < 1<<32 && width < 1<<16 && math.Abs(float64(x1)) < 1<<16 && math.Abs(float64(y1)) < 1<<16
	if tightBounds {
		padding = min(width, rad-.49)
	}
	if p.outsideRows(min(y1, y2)-padding, max(y1, y2)+padding) || p.outsideCols(min(x1, x2)-padding, max(x1, x2)+padding) {
		return
	}
	r := image.Rect(int(math.Floor(float64(min(x1, x2)-padding))), int(math.Floor(float64(min(y1, y2)-padding))),
		int(math.Ceil(float64(max(x1, x2)+padding))), int(math.Ceil(float64(max(y1, y2)+padding)))).Intersect(p.clip).Intersect(p.dst.Rect)
	if r.Empty() {
		return
	}
	p.solid = image.Rectangle{}
	inner := max(0, rad-1)
	inner2, outer2 := float32(inner*inner), float32(rad*rad)
	ink := uint32(c.R) | uint32(c.G)<<8 | uint32(c.B)<<16 | 0xff000000
	lanes := spreadRGBA(ink)
	ca := float32(c.A)
	pix := p.dst.Pix
	stride := p.dst.Stride
	rectMinX := p.dst.Rect.Min.X
	rowBase := p.dst.PixOffset(rectMinX, r.Min.Y)

	if length == 0 {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			py := float32(y) + .5
			b := py - y1
			b2 := float32(b * b)
			off := rowBase + (r.Min.X-rectMinX)*4
			for x := r.Min.X; x < r.Max.X; x++ {
				a := (float32(x) + .5) - x1
				distance := float32(a*a) + b2
				if distance < outer2 {
					if distance < inner2 && c.A == 255 {
						binary.LittleEndian.PutUint32(pix[off:off+4:off+4], ink)
					} else {
						alpha := c.A
						if distance >= inner2 {
							coverage := rad - float32(math.Sqrt(float64(distance)))
							if coverage <= 0 {
								off += 4
								continue
							}
							if coverage < 1 {
								alpha = uint8(ca * coverage)
							}
						}
						if alpha == 255 {
							binary.LittleEndian.PutUint32(pix[off:off+4:off+4], ink)
						} else if alpha != 0 {
							blendPacked(pix[off:off+4:off+4], lanes, uint64(alpha))
						}
					}
				}
				off += 4
			}
			rowBase += stride
		}
		return
	}

	// Step the dot and cross products in float64. Away from the ends,
	// |cross| / length gives the distance without a per-pixel projection.
	dx64, dy64 := float64(dx), float64(dy)
	length64 := dx64*dx64 + dy64*dy64
	sqrtLen := math.Sqrt(length64)
	invSqrtLen := 1.0 / sqrtLen
	// The float32 projection rounds the dot, squared length and quotient,
	// then the closest point, distance and coverage. Allow for these errors
	// in pixels, including cancellation when adding the origin back.
	const u = 0x1p-24
	margin := u * (2*(math.Abs(float64(x1))+math.Abs(float64(y1))) + 12*(math.Abs(dx64)+math.Abs(dy64)+float64(rad)+1))
	endMargin := margin * sqrtLen
	// Test the fractional part and extract the alpha with a single
	// conversion. Reserve one extra unit for truncation to fixed point.
	const unit = 1 << 16
	alphaScale := float64(ca) * unit
	guard := int(min(unit/2, margin*alphaScale+1))
	safe := uint16(unit - 2*guard)
	inside, outside := float64(inner)-margin, float64(rad)+margin
	innerCross, outerCross := inside*sqrtLen, outside*sqrtLen
	sloped := tightBounds && math.Abs(dy64) > 2 && r.Dx() > 4 && dx != 0
	var xCenter, invSlope, halfSpan float64
	var minY, maxY float32
	if sloped {
		// Offset by half a pixel so integer x denotes a pixel center.
		// Step in float64 to avoid accumulating float32 error on tall lines.
		invSlope = dx64 / dy64
		xCenter = float64(x1) - .5 + (float64(r.Min.Y)+.5-float64(y1))*invSlope
		minY, maxY = min(y1, y2), max(y1, y2)
		halfSpan = outerCross/math.Abs(dy64) + .05
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		py := float32(y) + .5
		// A horizontal stroke has the same perpendicular distance all
		// along a row, including the two rows retained for rounding.
		if dy == 0 && (py-y1)*(py-y1) >= outer2 {
			rowBase += stride
			continue
		}
		left, right := r.Min.X, r.Max.X
		if sloped {
			left = max(left, int(math.Ceil(xCenter-halfSpan)))
			right = min(right, int(math.Ceil(xCenter+halfSpan)))
			xCenter += invSlope
			if py-rad < minY || py+rad > maxY {
				a := x1 + (max(minY, py-rad)-y1)*float32(invSlope)
				b := x1 + (min(maxY, py+rad)-y1)*float32(invSlope)
				left = max(left, int(math.Floor(float64(min(a, b)-rad-.5))))
				right = min(right, int(math.Ceil(float64(max(a, b)+rad+.5))))
			}
		}
		if left < right {
			yProjection := float32((py - y1) * dy)
			rx, ry := float64(left)+.5-float64(x1), float64(py)-float64(y1)
			dot, cross := rx*dx64+ry*dy64, rx*dy64-ry*dx64
			off := rowBase + (left-rectMinX)*4
			for x := left; x < right; x, off, dot, cross = x+1, off+4, dot+dx64, cross+dy64 {
				magnitude := math.Abs(cross)
				if magnitude >= outerCross {
					continue
				}
				alpha := c.A
				if dot > endMargin && dot < length64-endMargin {
					if magnitude < innerCross {
						if c.A == 255 {
							binary.LittleEndian.PutUint32(pix[off:off+4:off+4], ink)
							continue
						}
						goto paint
					}
					distance := magnitude * invSqrtLen
					scaled := int((float64(rad) - distance) * alphaScale)
					// Subtract the lower guard and use the low 16 bits
					// to check both ends of the integer alpha interval.
					if uint16(scaled-guard) < safe {
						alpha = uint8(scaled >> 16)
						goto paint
					}
				}
				{
					// Recompute from the pixel center with explicit float32
					// rounding so FMA cannot change the final alpha.
					px := float32(x) + .5
					projection := float32((px-x1)*dx) + yProjection
					t := float32(0)
					if projection > 0 {
						t = 1
						if projection < length {
							t = projection / length
						}
					}
					a, b := px-(x1+float32(t*dx)), py-(y1+float32(t*dy))
					distance := float32(a*a) + float32(b*b)
					if !(distance < outer2) {
						continue
					}
					if distance >= inner2 {
						coverage := rad - float32(math.Sqrt(float64(distance)))
						if !(coverage > 0) {
							continue
						}
						if coverage < 1 {
							alpha = uint8(ca * coverage)
						}
					}
				}
			paint:
				if alpha == 255 {
					binary.LittleEndian.PutUint32(pix[off:off+4:off+4], ink)
				} else if alpha != 0 {
					blendPacked(pix[off:off+4:off+4], lanes, uint64(alpha))
				}
			}
		}
		rowBase += stride
	}
}

// UseMonospace selects the document's monospace face for subsequent Label and
// Measure calls in this canvas draw. The default face is Go Mono.
func (p *Painter) UseMonospace() {
	if *p.mono == nil {
		*p.mono = fonttext.NewMonospace()
	}
	p.text = *p.mono
}

func (p *Painter) Label(s string, x, y, size float32, c Color, bold bool) {
	p.drawLabel(s, x, y, size, c, bold, false)
}

func (p *Painter) drawLabel(s string, x, y, size float32, c Color, bold, italic bool) {
	// Widget colors are straight alpha; image/draw text expects premultiplied ink.
	a := uint32(c.A)
	ink := color.RGBA{uint8(uint32(c.R) * a / 255), uint8(uint32(c.G) * a / 255), uint8(uint32(c.B) * a / 255), c.A}
	under := color.RGBA{p.solidColor.R, p.solidColor.G, p.solidColor.B, 255}
	p.text.DrawStyled(p.dst, p.clip, s, (x+p.originX)*p.scale, (y+p.originY)*p.scale, size*p.scale, ink, bold, italic, p.solid, under)
	p.solid = image.Rectangle{}
}

func (p *Painter) Measure(s string, size float32, bold bool) (float32, float32) {
	return p.text.Measure(s, size, bold)
}

func opaquePixels(pixels []byte, stride, left, right, top, bottom int) bool {
	const alpha = 0xff000000ff000000
	for y := top; y < bottom; y++ {
		row := pixels[y*stride+4*left : y*stride+4*right]
		for len(row) >= 8 {
			if binary.LittleEndian.Uint64(row)&alpha != alpha {
				return false
			}
			row = row[8:]
		}
		if len(row) != 0 && row[3] != 255 {
			return false
		}
	}
	return true
}

// Sample the center of each destination pixel when shrinking. Sampling its
// top-left corner systematically drops the right and bottom edges of icons.
func imageSampleBias(src, dst int) int {
	if src > dst {
		return src / 2
	}
	return 0
}

func (p *Painter) opaqueImage(pixels []byte, stride int, dst, clip image.Rectangle, sw, sh, startX, biasY int) {
	dw, dh := dst.Dx(), dst.Dy()
	step, remainder := 4*(sw/dw), sw%dw
	first, phase := 4*(startX/dw), startX%dw
	previousY := -1
	var previous []byte
	for y := clip.Min.Y; y < clip.Max.Y; y++ {
		sy := ((y-dst.Min.Y)*sh + biasY) / dh
		row := p.dst.Pix[p.dst.PixOffset(clip.Min.X, y):p.dst.PixOffset(clip.Max.X, y)]
		if sy == previousY {
			copy(row, previous)
			continue
		}
		source := pixels[sy*stride:]
		off, rem := first, phase
		if sw == dw {
			copy(row, source[off:])
		} else if sw < dw {
			// Load once per run. Emit pairs while both samples still
			// refer to this pixel, then any odd or clipped last sample.
			for i := 0; i < len(row); off += 4 {
				pixel := binary.LittleEndian.Uint32(source[off : off+4])
				for rem < dw-sw && i+8 <= len(row) {
					binary.LittleEndian.PutUint64(row[i:i+8], uint64(pixel)*0x100000001)
					i += 8
					rem += 2 * sw
				}
				if rem < dw && i < len(row) {
					binary.LittleEndian.PutUint32(row[i:i+4], pixel)
					i += 4
					rem += sw
				}
				rem -= dw
			}
		} else {
			for i := 0; i+3 < len(row); i += 4 {
				binary.LittleEndian.PutUint32(row[i:i+4], binary.LittleEndian.Uint32(source[off:off+4]))
				off += step
				rem += remainder
				if rem >= dw {
					rem -= dw
					off += 4
				}
			}
		}
		previousY, previous = sy, row
	}
}

func (p *Painter) Image(img image.Image, r Rect) {
	if img == nil {
		return
	}
	p.solid = image.Rectangle{}
	r.X += p.originX
	r.Y += p.originY
	dst := r.pixels(p.scale)
	clip := dst.Intersect(p.clip).Intersect(p.dst.Rect)
	if clip.Empty() {
		return
	}
	src := img.Bounds()
	if src.Empty() {
		return
	}
	sw, sh := src.Dx(), src.Dy()
	dw, dh := max(dst.Dx(), 1), max(dst.Dy(), 1)
	biasX, biasY := imageSampleBias(sw, dw), imageSampleBias(sh, dh)
	startX := (clip.Min.X-dst.Min.X)*sw + biasX
	initSX, initRem := src.Min.X+startX/dw, startX%dw
	stepX, modX := sw/dw, sw%dw
	switch img := img.(type) {
	case *image.RGBA, *image.NRGBA:
		var pixels []byte
		var stride int
		rgba, premultiplied := img.(*image.RGBA)
		if premultiplied {
			pixels, stride = rgba.Pix, rgba.Stride
		} else {
			nrgba := img.(*image.NRGBA)
			pixels, stride = nrgba.Pix, nrgba.Stride
		}
		// A native upload band only samples part of the source. Check opacity
		// there, so a small repaint doesn't rescan an entire photo or video.
		left := initSX - src.Min.X
		right := ((clip.Max.X-1-dst.Min.X)*sw+biasX)/dw + 1
		top := ((clip.Min.Y-dst.Min.Y)*sh + biasY) / dh
		bottom := ((clip.Max.Y-1-dst.Min.Y)*sh+biasY)/dh + 1
		// For thumbnails, checking alpha at each sampled pixel costs less
		// than scanning all the rows and columns skipped by downsampling.
		if sw <= 2*dw && sh <= 2*dh && opaquePixels(pixels, stride, left, right, top, bottom) {
			p.opaqueImage(pixels, stride, dst, clip, sw, sh, startX, biasY)
			return
		}
		for y := clip.Min.Y; y < clip.Max.Y; y++ {
			sy := ((y-dst.Min.Y)*sh + biasY) / dh
			row := p.dst.Pix[p.dst.PixOffset(clip.Min.X, y):p.dst.PixOffset(clip.Max.X, y)]
			source := pixels[sy*stride:]
			srcOff, rem := 4*left, initRem
			for i := 0; i+3 < len(row); i += 4 {
				s := source[srcOff : srcOff+4 : srcOff+4]
				a := s[3]
				if a == 255 {
					binary.LittleEndian.PutUint32(row[i:i+4], binary.LittleEndian.Uint32(s))
				} else if a != 0 {
					cr, cg, cb := s[0], s[1], s[2]
					if premultiplied {
						cr = uint8(uint32(cr) * 0xffff / uint32(a) >> 8)
						cg = uint8(uint32(cg) * 0xffff / uint32(a) >> 8)
						cb = uint8(uint32(cb) * 0xffff / uint32(a) >> 8)
					}
					ink := uint32(cr) | uint32(cg)<<8 | uint32(cb)<<16 | 0xff000000
					blendPacked(row[i:i+4], spreadRGBA(ink), uint64(a))
				}
				srcOff += 4 * stepX
				rem += modX
				if rem >= dw {
					rem -= dw
					srcOff += 4
				}
			}
		}
		return
	case *image.YCbCr:
		previousY := src.Min.Y - 1
		var previous []byte
		for y := clip.Min.Y; y < clip.Max.Y; y++ {
			sy := src.Min.Y + ((y-dst.Min.Y)*sh+biasY)/dh
			row := p.dst.Pix[p.dst.PixOffset(clip.Min.X, y):p.dst.PixOffset(clip.Max.X, y)]
			if sy == previousY {
				copy(row, previous)
				continue
			}
			yRow := (sy - img.Rect.Min.Y) * img.YStride
			var cRow int
			switch img.SubsampleRatio {
			case image.YCbCrSubsampleRatio420, image.YCbCrSubsampleRatio440:
				cRow = (sy/2 - img.Rect.Min.Y/2) * img.CStride
			default:
				cRow = (sy - img.Rect.Min.Y) * img.CStride
			}
			sx, rem := initSX, initRem
			for i := 0; i+3 < len(row); i += 4 {
				yi := yRow + (sx - img.Rect.Min.X)
				var ci int
				switch img.SubsampleRatio {
				case image.YCbCrSubsampleRatio422, image.YCbCrSubsampleRatio420:
					ci = cRow + (sx/2 - img.Rect.Min.X/2)
				case image.YCbCrSubsampleRatio411:
					ci = cRow + (sx/4 - img.Rect.Min.X/4)
				case image.YCbCrSubsampleRatio410:
					ci = ((sy/2 - img.Rect.Min.Y/2) * img.CStride) + (sx/4 - img.Rect.Min.X/4)
				default:
					ci = cRow + (sx - img.Rect.Min.X)
				}
				r, g, b := color.YCbCrToRGB(img.Y[yi], img.Cb[ci], img.Cr[ci])
				row[i], row[i+1], row[i+2], row[i+3] = r, g, b, 255
				sx += stepX
				rem += modX
				if rem >= dw {
					rem -= dw
					sx++
				}
			}
			previousY = sy
			previous = row
		}
		return
	case *image.Gray:
		previousY := src.Min.Y - 1
		var previous []byte
		for y := clip.Min.Y; y < clip.Max.Y; y++ {
			sy := src.Min.Y + ((y-dst.Min.Y)*sh+biasY)/dh
			row := p.dst.Pix[p.dst.PixOffset(clip.Min.X, y):p.dst.PixOffset(clip.Max.X, y)]
			if sy == previousY {
				copy(row, previous)
				continue
			}
			source := img.Pix[(sy-src.Min.Y)*img.Stride:]
			sx, rem := initSX, initRem
			srcOff := sx - src.Min.X
			for i := 0; i+3 < len(row); i += 4 {
				v := source[srcOff]
				row[i], row[i+1], row[i+2], row[i+3] = v, v, v, 255
				srcOff += stepX
				rem += modX
				if rem >= dw {
					rem -= dw
					srcOff++
				}
			}
			previousY = sy
			previous = row
		}
		return
	}
	for y := clip.Min.Y; y < clip.Max.Y; y++ {
		sy := src.Min.Y + ((y-dst.Min.Y)*sh+biasY)/dh
		row := p.dst.Pix[p.dst.PixOffset(clip.Min.X, y):p.dst.PixOffset(clip.Max.X, y)]
		sx, rem := initSX, initRem
		for i := 0; i+3 < len(row); i += 4 {
			c := color.NRGBAModel.Convert(img.At(sx, sy)).(color.NRGBA)
			if c.A == 255 {
				row[i], row[i+1], row[i+2], row[i+3] = c.R, c.G, c.B, 255
			} else if c.A != 0 {
				ink := uint32(c.R) | uint32(c.G)<<8 | uint32(c.B)<<16 | 0xff000000
				blendPacked(row[i:i+4], spreadRGBA(ink), uint64(c.A))
			}
			sx += stepX
			rem += modX
			if rem >= dw {
				rem -= dw
				sx++
			}
		}
	}
}
func (p *Painter) Shadow(r Rect, radius float32) {
	for i := 5; i >= 1; i-- {
		d := float32(i)
		p.RoundRect(Rect{r.X - d, r.Y - d + 2, r.W + d*2, r.H + d*2}, radius+d, RGBA(0, 0, 0, 3))
	}
}

func (p *Painter) panelShadow(r Rect, radius float32, opaqueCenter bool) {
	if !opaqueCenter {
		p.Shadow(r, radius)
		return
	}
	// When an opaque panel paints right over the center, skip shadow layers inside its safe interior.
	hole := Rect{r.X + p.originX + radius, r.Y + p.originY + radius, r.W - 2*radius, r.H - 2*radius}.pixels(p.scale).Inset(1).Intersect(p.clip)
	if hole.Empty() {
		p.Shadow(r, radius)
		return
	}
	saved := p.clip
	for _, band := range [...]image.Rectangle{
		image.Rect(saved.Min.X, saved.Min.Y, saved.Max.X, hole.Min.Y),
		image.Rect(saved.Min.X, hole.Max.Y, saved.Max.X, saved.Max.Y),
		image.Rect(saved.Min.X, hole.Min.Y, hole.Min.X, hole.Max.Y),
		image.Rect(hole.Max.X, hole.Min.Y, saved.Max.X, hole.Max.Y),
	} {
		if !band.Empty() {
			p.clip = band
			p.Shadow(r, radius)
		}
	}
	p.clip = saved
}

func mix(a, b Color, t float32) Color {
	return Color{R: uint8(float32(a.R)*(1-t) + float32(b.R)*t), G: uint8(float32(a.G)*(1-t) + float32(b.G)*t), B: uint8(float32(a.B)*(1-t) + float32(b.B)*t), A: uint8(float32(a.A)*(1-t) + float32(b.A)*t)}
}

func darkBackground(c Color) bool {
	return 299*int(c.R)+587*int(c.G)+114*int(c.B) < 128000
}

func (v *view) paint(p *Painter, e *Element, disabled bool) {
	if e.has(flagHidden) || !e.rect.pixels(v.scale).Inset(-e.paintPadding(v.scale)).Overlaps(p.clip) {
		return
	}
	oldClip := p.clip
	r := e.rect
	caption := e.captionControl()
	var title Rect
	if caption != nil {
		r = floatingFrame(r)
		title = v.floatingTitleBounds(p, caption, r)
	}
	v.paintFocus(p, e, r, title)
	p.clip = p.clip.Intersect(e.clip.pixels(v.scale))
	fieldClip := p.clip
	disabled = disabled || e.has(flagDisabled)
	t := &v.theme
	primary := t.Accent
	s := &e.style
	font := v.font(e)
	fg, bg := t.Text, Color{}
	switch s.tone {
	case mutedText:
		fg = t.Muted
	case dangerText:
		fg = t.Danger
	case primaryText:
		fg = t.AccentText
	case sidebarSurface:
		bg = t.Sidebar
	case mutedSurface:
		bg = t.Raised
	case primarySurface:
		bg = primary
	case subtleSurface:
		bg = t.Raised
	case groupSurface, segmentSurface:
		bg = fieldSurface(t, e)
	case commandSurface:
		bg = t.Surface
	case sheetSurface, drawerSurface, dialogSurface:
		bg = t.Background
	}
	if s.has(styleFgSet) {
		fg = s.fg
	}
	if disabled {
		if e.kind != kButton || e.pagination != 0 {
			fg = mix(fg, t.Surface, .55)
		}
		primary = mix(primary, t.Surface, .55)
	}
	if s.has(styleBgSet) {
		bg = s.bg
	} else if s.has(styleCard) && s.tone != dialogSurface {
		bg = t.Surface
	}
	border := t.Border
	if e.kind == kInput || e.kind == kEditor || e.kind == kSelect ||
		(e.kind == kButton && e.style.button == outlinedButton && !e.has(flagPrimary)) || s.tone == groupSurface || e.kind == kCheck || e.kind == kRadio || e.kind == kSwitch {
		border = t.InputBorder
	}
	if s.has(styleBorderSet) && s.border.A != 0 {
		border = s.border
	}
	if !disabled && v.hover == e && e.onHover == nil {
		border = mix(border, t.Ring, .45)
	}
	if v.focused == e && (v.focusVisible || e.kind == kInput || e.kind == kEditor) {
		border = t.Ring
	}
	if s.has(styleCard) {
		// Start below the last pixel of the frame, even at fractional scales.
		// A parent ending at the card edge must clip the entire shadow.
		shadow := r
		shadow.Y += CardShadowHeight
		band := shadow.pixels(v.scale)
		band.Min.Y = r.pixels(v.scale).Max.Y
		if clip := oldClip.Intersect(band); !clip.Empty() {
			clipped := p.clip
			p.clip = clip
			alpha := uint8(10)
			if darkBackground(t.Background) {
				alpha = 40
			}
			p.RoundRect(shadow, s.radius, RGBA(0, 0, 0, alpha))
			p.clip = clipped
		}
	}
	if p.clip.Empty() {
		p.clip = oldClip
		return
	}
	// A transparent border color removes the border instead of filling the
	// element with the theme border under a translucent background.
	if s.tone == groupSurface && v.focusVisible && v.focused != nil && v.focused.parent == e {
		border = t.Ring
	}
	if s.tone == groupSurface || s.tone == segmentSurface {
		p.frame(r, s.radius, border, bg)
	} else if s.has(styleCard) && !s.has(styleBorderSet) || s.has(styleBorderSet) && s.border.A != 0 {
		inner := Rect{r.X + 1, r.Y + 1, r.W - 2, r.H - 2}
		// A damaged area inside the opaque center cannot contain border pixels.
		// Skip painting the border underneath pixels the surface replaces.
		if s.has(styleCard) && bg.A == 255 && p.clip.In(inner.pixels(p.scale).Inset(int(math.Ceil(float64((s.radius+1)*p.scale))))) {
			p.fillPixels(p.clip, bg)
		} else {
			p.RoundRect(r, s.radius, border)
			p.RoundRect(inner, max(0, s.radius-1), bg)
		}
	} else if s.tone == drawerSurface {
		p.frame(Rect{r.X - 1, r.Y, r.W + 2, r.H + 16}, s.radius, t.Border, bg)
		p.RoundRect(Rect{r.X + (r.W-100)/2, r.Y + 14, 100, 8}, 4, t.Raised)
	} else if bg.A != 0 {
		p.RoundRect(r, s.radius, bg)
		if s.tone == sidebarSurface {
			p.Rect(Rect{r.X + r.W - 1, r.Y, 1, r.H}, t.Border)
		} else if s.tone == sheetSurface {
			p.Rect(Rect{r.X, r.Y, 1, r.H}, t.Border)
		}
	}
	label := func(text string, box Rect, color Color, bold bool, center bool) {
		tw, th := v.text.Measure(text, font, bold)
		x := box.X
		if center {
			x += (box.W - tw) / 2
		}
		p.Label(text, x, box.Y+(box.H-th)/2, font, color, bold)
	}
	switch e.kind {
	case kVirtualList:
		p.Rect(r, t.Surface)
		for _, c := range e.children {
			v.paint(p, c, disabled)
		}
		if e.maxScroll() > 0 {
			_, thumb := scrollbar(e)
			offset := float32(5)
			if e.virtual.options.ScrollbarLeft {
				offset = 3
			}
			p.RoundRect(Rect{thumb.X + offset, thumb.Y, 3, thumb.H}, 2, t.Border)
		}
	case kBox, kVirtualRow:
		if e.busy != nil {
			v.paintBusy(p, e, r, fg)
			break
		}
		if e.kind == kVirtualRow {
			l := e.parent.virtual
			index := int(e.rowIndex)
			selected := l.isChosen(l.key(index))
			if selected || v.hover == e || l.header(index) {
				p.Rect(r, t.Raised)
			}
		}
		for _, c := range e.children {
			v.paint(p, c, disabled)
		}
		if e.has(flagScrollable) && e.maxScroll() > 0 {
			thumb := max(24, r.H*r.H/e.contentH)
			y := r.Y + (r.H-thumb)*e.scroll/e.maxScroll()
			p.RoundRect(Rect{r.X + r.W - 5, y, 3, thumb}, 2, mix(t.Border, t.Muted, .3))
		}
	case kText:
		if v.textSelect != nil {
			v.paintTextSelection(p, e)
		}
		if e.has(flagPlainMarkdown) {
			p.Label(e.text, r.X, r.Y, font, fg, s.has(styleBold))
		} else {
			label(v.labelText(e), r, fg, s.has(styleBold), false)
		}
	case kRichText:
		if v.textSelect != nil {
			v.paintTextSelection(p, e)
		}
		draw := func(sp Span, text string, x, y float32) {
			c := fg
			if sp.Color.A != 0 {
				c = sp.Color
			}
			if sp.Link != "" {
				c = t.Accent
			}
			p.drawLabel(text, x, y, font, c, sp.Bold || s.has(styleBold), sp.Italic)
		}
		if rw := e.richWrap; rw != nil {
			for _, run := range rw.runs[rw.firstAt(e.clip.Y-r.Y):] {
				y := r.Y + run.rect.Y
				if y >= e.clip.Y+e.clip.H {
					break
				}
				draw(e.spans[run.span], run.text, r.X+run.rect.X, y)
			}
			break
		}
		x := r.X
		for _, sp := range e.spans {
			draw(sp, sp.Text, x, r.Y)
			sw, _ := v.text.Measure(sp.Text, font, sp.Bold || s.has(styleBold))
			x += sw
		}
	case kButton:
		if e.pagination != 0 {
			v.paintPageButton(p, e, r, fg, border, disabled)
			break
		}
		v.paintButton(p, e, r, fg, border, disabled)
		if s.button == segmentButton && r.X > e.parent.rect.X+1 {
			p.Rect(Rect{r.X, r.Y, 1, r.H}, t.InputBorder)
		}
	case kInput, kEditor:
		if e.otpLength > 0 {
			inner := r
			inner.W = e.otpSlot(e.otpLength-1).X + e.otpSlot(0).W - r.X
			p.frame(inner, s.radius, border, fieldSurface(t, e))
			for i := range e.otpLength {
				slot := e.otpSlot(i)
				if i > 0 {
					p.Rect(Rect{slot.X, slot.Y + 1, 1, slot.H - 2}, border)
				}
				if v.focused == e && i == min(e.cursor, e.otpLength-1) {
					p.frame(slot, 4, t.Ring, fieldSurface(t, e))
					if i == len(e.text) {
						p.Rect(v.inputCaretRect(e, slot.X+slot.W/2, slot.Y), t.Text)
					}
				}
				if i >= min(e.anchor, e.cursor) && i < max(e.anchor, e.cursor) {
					p.RoundRect(Rect{slot.X + 3, slot.Y + 3, slot.W - 6, slot.H - 6}, 4, t.Raised)
				}
				if i < len(e.text) {
					label(e.text[i:i+1], slot, fg, false, true)
				}
			}
			break
		}
		bc := border
		if v.focused == e {
			bc = t.Ring
		}
		if e.parent == nil || e.parent.style.tone != groupSurface && e.parent.style.tone != commandSurface {
			p.frame(r, s.radius, bc, fieldSurface(t, e))
		}
		inner := v.inputInner(e)
		if e.kind == kEditor {
			clip := p.clip
			p.clip = clip.Intersect(Rect{r.X + 1, r.Y + 1, 48, r.H - 2}.pixels(v.scale))
			p.RoundRect(Rect{r.X + 1, r.Y + 1, r.W - 2, r.H - 2}, max(0, s.radius-1), t.Raised)
			p.clip = clip
			v.paintSource(p, e, inner, font, fg)
			if e.maxScroll() > 0 {
				_, thumb := scrollbar(e)
				p.RoundRect(Rect{thumb.X + 3, thumb.Y, 3, thumb.H}, 2, mix(t.Border, t.Muted, .3))
			}
			break
		}
		p.clip = p.clip.Intersect(inner.pixels(v.scale))
		text, password := e.text, e.password
		ink := fg
		if text == "" && (v.focused != e || v.preedit == "") {
			text = e.emptyFieldText()
			if v.showsFieldHint(e) {
				text = e.placeholder
			}
			password = false
			ink = t.Muted
		}
		if e.inputWrap != nil && e.text != "" {
			v.paintWrappedInput(p, e, inner, font, ink)
		} else {
			v.paintSelection(p, e, inner, font)
			lineH := v.inputLineHeight(font)
			if e.multiline && text == e.text {
				s := e.sourceIndex()
				clipTop := max(inner.Y, float32(p.clip.Min.Y)/p.scale)
				clipBottom := min(inner.Y+inner.H, float32(p.clip.Max.Y)/p.scale)
				first := max(0, int((clipTop-inner.Y+e.scroll)/lineH)-1)
				if first < s.count {
					pos := s.head(text, first).pos
					for row := first; row < s.count; row++ {
						y := inner.Y + float32(row)*lineH - e.scroll
						if y > clipBottom {
							break
						}
						end := lineEnd(text, pos)
						if y+lineH >= inner.Y {
							p.Label(inputDisplayLine(text[pos:end], password), inner.X-e.scrollX, y, font, ink, false)
						}
						pos = end + 1
					}
				}
			} else {
				p.Label(inputDisplayLine(text, password), inner.X-e.scrollX, inner.Y-e.scroll, font, ink, false)
			}
		}
		if v.focused == e && !e.readOnly {
			x, y := v.caretPosition(e, inner)
			p.Rect(v.inputCaretRect(e, x, y), t.Accent)
		}
		v.paintPreedit(p, e, inner, font, fg)
		if e.multiline && (e.readOnly || e.inputWrap != nil) && e.maxScroll() > 0 {
			p.clip = fieldClip
			_, thumb := scrollbar(e)
			p.RoundRect(Rect{thumb.X + 3, thumb.Y, 3, thumb.H}, 2, mix(t.Border, t.Muted, .3))
		}
	case kCheck, kRadio, kSwitch:
		cx, cy := r.X+8, r.Y+r.H/2
		textX := r.X + 24
		if e.kind == kSwitch {
			track, thumb := t.InputBorder, t.Background
			bounds := switchTrack(r)
			knob := bounds.X + 9
			dark := darkBackground(t.Background)
			if e.checked {
				track = t.Accent
				knob = bounds.X + bounds.W - 9
				if dark {
					thumb = t.AccentText
				}
			} else if dark {
				track.A = uint8(uint16(track.A) * 4 / 5)
				thumb = t.Text
			}
			if disabled {
				track.A /= 2
				thumb = mix(t.Background, thumb, .5)
			}
			p.RoundRect(bounds, bounds.H/2, track)
			p.Circle(knob, cy, 8, thumb)
			textX = r.X + switchTrackWidth + 10
		} else if e.kind == kRadio {
			p.Circle(cx, cy, 8, border)
			p.Circle(cx, cy, 7, fieldSurface(t, e))
			if e.checked {
				p.Circle(cx, cy, 4, primary)
			}
		} else {
			b := border
			if e.checked {
				b = primary
			}
			p.RoundRect(Rect{r.X, cy - 8, 16, 16}, 4, b)
			if e.checked {
				p.Line(r.X+4, cy, r.X+7, cy+3, 1.8, t.AccentText)
				p.Line(r.X+7, cy+3, r.X+12, cy-3, 1.8, t.AccentText)
			} else {
				p.RoundRect(Rect{r.X + 1, cy - 7, 14, 14}, 3, fieldSurface(t, e))
			}
		}
		label(e.text, Rect{textX, r.Y, r.W - (textX - r.X), r.H}, fg, s.has(styleBold), false)
	case kSlider:
		cy := r.Y + r.H/2
		track := Rect{r.X + 8, cy - 3, r.W - 16, 6}
		fraction := sliderFraction(e, e.value)
		start, end := float32(0), fraction
		if interval := e.interval; interval != nil {
			start, end = fraction, sliderFraction(e, interval.high)
		}
		p.RoundRect(track, 3, t.Raised)
		p.RoundRect(Rect{track.X + start*track.W, track.Y, track.W * (end - start), track.H}, 3, primary)
		thumb := func(at float32) {
			x := track.X + track.W*at
			p.Circle(x, cy, 8, primary)
			p.Circle(x, cy, 7, RGB(255, 255, 255))
		}
		thumb(fraction)
		if e.interval != nil {
			thumb(end)
		}
	case kProgress:
		p.RoundRect(r, r.H/2, mix(backgroundUnder(t, e), t.Accent, .2))
		p.RoundRect(Rect{r.X, r.Y, r.W * float32(e.value), r.H}, r.H/2, primary)
	case kSelect:
		if e.floatingLabel == "" || caption != nil {
			p.frame(r, s.radius, border, fieldSurface(t, e))
		}
		str, selected := e.selectLabel(e.selected)
		ink := t.Muted
		if selected {
			ink = fg
		}
		box := selectTextBox(r)
		saved := p.clip
		if e.floatingLabel != "" {
			p.clip = p.clip.Intersect(box.pixels(v.scale))
		}
		label(str, box, ink, false, false)
		p.clip = saved
		x, y := r.X+r.W-18, r.Y+r.H/2
		p.Line(x-4, y-2, x, y+2, 1.5, t.Muted)
		p.Line(x, y+2, x+4, y-2, 1.5, t.Muted)
	case kSeparator:
		p.Rect(r, t.Border)
	case kList, kTable, kTree:
		v.paintRows(p, e, fg)
	case kImage:
		if e.bitmap != nil {
			p.Image(e.bitmap, r)
		}
	case kCanvas:
		if e.draw != nil {
			canvas := v.canvas
			if canvas == nil {
				canvas = &Painter{}
			}
			v.canvas = nil // Keep this painter private to the active draw callback.
			*canvas = *p
			canvas.originX, canvas.originY = r.X, r.Y
			canvas.disabled = disabled
			canvas.bounds = Rect{W: r.W, H: r.H}
			e.draw(canvas)
			*canvas = Painter{}
			v.canvas = canvas
			p.solid = image.Rectangle{}
		}
	}
	if title.W > 0 {
		p.clip = fieldClip
		p.Rect(Rect{title.X - 4, r.Y, title.W + 8, 1}, fieldSurface(t, e))
		p.clip = fieldClip.Intersect(title.pixels(v.scale))
		ink := t.Muted
		if disabled || caption.has(flagDisabled) {
			ink = mix(ink, t.Surface, .45)
		}
		p.Label(caption.floatingLabel, title.X, title.Y, min(float32(12), v.font(caption)), ink, false)
	}
	p.clip = oldClip
}

const switchTrackWidth = 32

func switchTrack(r Rect) Rect {
	return Rect{r.X, r.Y + r.H/2 - 9, switchTrackWidth, 18}
}

func (v *view) paintFocus(p *Painter, e *Element, r, title Rect) {
	group := e.style.tone == groupSurface && v.focused != nil && v.focused.parent == e
	if (v.focused == e || group) && v.focusVisible {
		t := v.theme
		radius := e.style.radius
		if e.kind == kSwitch {
			r = switchTrack(r)
			radius = r.H / 2
		}
		if e.otpLength > 0 || e.parent != nil && (e.parent.style.tone == commandSurface || e.parent.style.tone == groupSurface) {
			return
		}
		ring := Rect{r.X - 3, r.Y - 3, r.W + 6, r.H + 6}
		ink := RGBA(t.Ring.R, t.Ring.G, t.Ring.B, 128)
		if title.W > 0 {
			// Leave the original parent surface visible in the notch above the frame.
			gap := (Rect{title.X - 4, r.Y - 3, title.W + 8, 3}).pixels(v.scale).Intersect(p.clip)
			if !gap.Empty() {
				clip := p.clip
				for _, part := range [...]image.Rectangle{
					image.Rect(clip.Min.X, clip.Min.Y, gap.Min.X, clip.Max.Y),
					image.Rect(gap.Max.X, clip.Min.Y, clip.Max.X, clip.Max.Y),
					image.Rect(gap.Min.X, gap.Max.Y, gap.Max.X, clip.Max.Y),
				} {
					p.clip = part
					if !part.Empty() {
						p.RoundRect(ring, radius+3, ink)
					}
				}
				p.clip = clip
				return
			}
		}
		p.RoundRect(ring, radius+3, ink)
	}
}

func (v *view) paintRows(p *Painter, e *Element, fg Color) {
	originalClip := p.clip
	r, t, font := e.rect, v.theme, v.font(e)
	if t.Surface != p.solidColor || !p.clip.In(p.solid) {
		p.RoundRect(r, e.style.radius, t.Surface)
	}
	header, rowH := e.headerHeight(), e.rowHeight()
	count := e.rowCount()
	menuList := e.style.tone == commandSurface || e.style.tone == suggestionSurface
	hovered := -1
	if v.hover == e && (e.kind == kTable || menuList) {
		hovered = v.hoveredRow
	}
	y0 := r.Y + header
	p.clip = p.clip.Intersect(Rect{r.X, y0, r.W, r.H - header}.pixels(v.scale))
	first := max(0, int((e.scroll+float32(p.clip.Min.Y)/p.scale-y0)/rowH)-1)
	last := min(count, int((e.scroll+float32(p.clip.Max.Y)/p.scale-y0)/rowH)+2)
	// Rows rasterize in their anchor's frame, shifted by whole device pixels.
	anchor, offset := e.rowFrame(e.scroll, v.scale)
	dst, shift := p.dst, image.Pt(0, offset)
	v.rowSurface = *dst
	v.rowSurface.Rect = dst.Rect.Add(shift)
	p.dst, p.clip = &v.rowSurface, p.clip.Add(shift)
	if !p.solid.Empty() {
		p.solid = p.solid.Add(shift)
	}
	var th, flex float32
	if !p.clip.Empty() && first < last {
		_, th = v.text.Measure("Ag", font, false)
	} else {
		last = first
	}
	if e.kind == kTable {
		flex = flexibleColumnWidth(e)
	}
	for i := first; i < last; i++ {
		bodyClip := p.clip
		y := y0 + float32(i-anchor)*rowH
		rr := Rect{r.X, y, r.W, rowH}
		p.clip = p.clip.Intersect(rr.pixels(v.scale))
		if p.clip.Empty() {
			p.clip = bodyClip
			continue
		}
		if e.selected == i || hovered == i {
			fill := t.Raised
			if e.selected != i {
				fill = mix(t.Surface, t.Raised, .5)
			}
			if menuList {
				p.RoundRect(rr, 4, fill)
			} else {
				p.Rect(rr, fill)
			}
		}
		if e.kind == kTable && i+1 < e.rowCount() {
			p.Rect(Rect{rr.X, rr.Y + rr.H - 1, rr.W, 1}, t.Border)
		}
		ty := y + (rowH-th)/2
		switch e.kind {
		case kList:
			name := e.listText(i)
			if e.style.tone == suggestionSurface && name == e.text {
				p.icon(checkIcon, rr.X+rr.W-12, rr.Y+rr.H/2, fg)
			}
			x := r.X + 12
			if menuList {
				x = r.X + 8
			}
			p.Label(name, x, ty, font, fg, false)
		case kTree:
			tr := e.visibleTree[i]
			x := r.X + 12 + float32(tr.depth)*18
			if len(tr.node.Children) > 0 {
				if e.expanded[tr.node] {
					p.Line(x, y+15, x+4, y+19, 1.4, t.Muted)
					p.Line(x+4, y+19, x+8, y+15, 1.4, t.Muted)
				} else {
					p.Line(x+2, y+13, x+6, y+17, 1.4, t.Muted)
					p.Line(x+6, y+17, x+2, y+21, 1.4, t.Muted)
				}
			}
			p.Label(tr.node.Label, x+18, ty, font, fg, false)
		case kTable:
			index := i
			if len(e.order) > 0 {
				index = e.order[i]
			}
			x := r.X
			for col, c := range e.columns {
				width := c.Width
				if width <= 0 {
					width = flex
				}
				if col < len(e.rows[index]) {
					saved := p.clip
					p.clip = p.clip.Intersect(Rect{x, y, width, rowH}.pixels(v.scale))
					if !p.clip.Empty() {
						p.Label(e.rows[index][col], x+14, ty, font, fg, false)
					}
					p.clip = saved
				}
				x += width
			}
		}
		p.clip = bodyClip
	}
	p.dst, p.clip = dst, originalClip
	v.rowSurface = image.RGBA{}
	if !p.solid.Empty() {
		p.solid = p.solid.Sub(shift)
	}
	headerClip := p.clip.Intersect(Rect{r.X, r.Y, r.W, header}.pixels(v.scale))
	if e.kind == kTable && !headerClip.Empty() {
		p.clip = headerClip
		p.Rect(Rect{r.X, r.Y + header - 1, r.W, 1}, t.Border)
		x := r.X
		for _, c := range e.columns {
			p.Label(c.Title, x+14, r.Y+12, font-1, t.Muted, true)
			width := c.Width
			if width <= 0 {
				width = flex
			}
			x += width
		}
		p.clip = originalClip
	}
	if thumb := e.rowScrollThumb(e.scroll); thumb.H > 0 {
		p.RoundRect(thumb, 2, mix(t.Border, t.Muted, .3))
	}
}

// rowFrame splits a row widget's scroll offset into an anchor row and the
// whole device pixels its rows are shifted by. Rows rasterize at coordinates
// relative to the anchor, which stay the same while scrolling, so moving
// between offsets of one anchor moves the pixels exactly; retained pixels can
// then be copied at any scale. Rows sit within half a device pixel of
// their logical position.
func (e *Element) rowFrame(scroll, scale float32) (anchor, offset int) {
	const span = 256
	rowH := float64(e.rowHeight())
	anchor = max(0, int(float64(scroll)/rowH)) / span * span
	offset = int(math.Round((float64(scroll) - float64(anchor)*rowH) * float64(scale)))
	return anchor, offset
}

func (e *Element) rowScrollThumb(scroll float32) Rect {
	r, header := e.rect, e.headerHeight()
	track := r.H - header
	total := float32(e.rowCount()) * e.rowHeight()
	if total <= track {
		return Rect{}
	}
	thumb := max(24, track*track/total)
	y := r.Y + header + (track-thumb)*scroll/max(1, e.maxScroll())
	return Rect{r.X + r.W - 5, y, 3, thumb}
}

func flexibleColumnWidth(e *Element) float32 {
	fixed := float32(0)
	flex := 0
	for _, c := range e.columns {
		if c.Width > 0 {
			fixed += c.Width
		} else {
			flex++
		}
	}
	return max(40, (e.rect.W-fixed)/float32(max(1, flex)))
}

func (v *view) paintPreedit(p *Painter, e *Element, inner Rect, font float32, ink Color) {
	if v.focused != e || v.preedit == "" {
		return
	}
	clip := p.clip
	p.clip = clip.Intersect(inner.pixels(v.scale))
	x, y := v.caretPosition(e, inner)
	line := v.inputLineHeight(font)
	width := max(2, v.inputAdvance(v.preedit, font))
	p.Rect(Rect{x, y, width, line}, v.theme.Surface)
	p.Label(v.preedit, x, y, font, ink, false)
	p.Rect(Rect{x, y + line - 1, width, 1}, v.theme.Accent)
	if v.preeditCaret >= 0 {
		at := min(v.preeditCaret, len(v.preedit))
		for at > 0 && at < len(v.preedit) && !utf8.RuneStart(v.preedit[at]) {
			at--
		}
		p.Rect(v.inputCaretRect(e, x+v.inputAdvance(v.preedit[:at], font), y), v.theme.Accent)
	}
	p.clip = clip
}

func (v *view) paintSelection(p *Painter, e *Element, inner Rect, font float32) {
	if v.focused != e || e.cursor == e.anchor {
		return
	}
	start, end := min(e.cursor, e.anchor), max(e.cursor, e.anchor)
	lineH := v.inputLineHeight(font)
	if !e.multiline {
		before := inputDisplayLine(e.text[:runeByteOffset(e.text, start)], e.password)
		through := inputDisplayLine(e.text[:runeByteOffset(e.text, end)], e.password)
		x, endX := v.inputAdvance(before, font), v.inputAdvance(through, font)
		p.Rect(Rect{inner.X + x - e.scrollX, inner.Y - e.scroll, endX - x, lineH}, mix(v.theme.Surface, v.theme.Accent, .2))
		return
	}
	s := e.sourceIndex()
	first := max(0, int((float32(p.clip.Min.Y)/p.scale-inner.Y+e.scroll)/lineH)-1)
	if first >= s.count {
		return
	}
	head := s.head(e.text, first)
	pos, lineStart := head.pos, head.rune
	for row := first; row < s.count; row++ {
		y := inner.Y + float32(row)*lineH - e.scroll
		if y*p.scale > float32(p.clip.Max.Y) || lineStart >= end {
			break
		}
		lineEndPos := lineEnd(e.text, pos)
		line := e.text[pos:lineEndPos]
		count := utf8.RuneCountInString(line)
		a, b := max(start, lineStart), min(end, lineStart+count)
		if a < b && (y+lineH)*p.scale >= float32(p.clip.Min.Y) {
			before := inputDisplayLine(line[:runeByteOffset(line, a-lineStart)], e.password)
			through := inputDisplayLine(line[:runeByteOffset(line, b-lineStart)], e.password)
			x, endX := v.inputAdvance(before, font), v.inputAdvance(through, font)
			p.Rect(Rect{inner.X + x - e.scrollX, y, endX - x, lineH}, mix(v.theme.Surface, v.theme.Accent, .2))
		}
		lineStart += count + 1
		pos = lineEndPos + 1
	}
}
