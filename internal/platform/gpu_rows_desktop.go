//go:build ((linux && !android) || windows || (darwin && !ios)) && (amd64 || arm64)

package platform

import "image"

// A large scrolling viewport can use its own texture rows as a circular
// buffer. Pixels outside rect keep their normal texture coordinates.
type textureRows struct {
	rect   image.Rectangle
	offset int
}

// parts splits a logical rectangle at the viewport and at its wrap point.
// Each part occupies the same columns, shifted by dy rows in the texture.
func (rows textureRows) parts(r image.Rectangle, visit func(part image.Rectangle, dy int)) {
	if rows.offset == 0 || !r.Overlaps(rows.rect) {
		visit(r, 0)
		return
	}
	if !r.In(rows.rect) {
		var outside [4]image.Rectangle
		for _, piece := range subtractRect(outside[:0], r, rows.rect) {
			visit(piece, 0)
		}
		r = r.Intersect(rows.rect)
	}
	cut := rows.rect.Max.Y - rows.offset
	if r.Min.Y < cut {
		part := r
		part.Max.Y = min(r.Max.Y, cut)
		visit(part, rows.offset)
	}
	if r.Max.Y > cut {
		r.Min.Y = max(r.Min.Y, cut)
		visit(r, rows.offset-rows.rect.Dy())
	}
}

// subtractRect appends the parts of a outside b, as at most four rects.
func subtractRect(dst []image.Rectangle, a, b image.Rectangle) []image.Rectangle {
	i := a.Intersect(b)
	if i.Empty() {
		return append(dst, a)
	}
	for _, r := range [...]image.Rectangle{
		image.Rect(a.Min.X, a.Min.Y, a.Max.X, i.Min.Y),
		image.Rect(a.Min.X, i.Max.Y, a.Max.X, a.Max.Y),
		image.Rect(a.Min.X, i.Min.Y, i.Min.X, i.Max.Y),
		image.Rect(i.Max.X, i.Min.Y, a.Max.X, i.Max.Y),
	} {
		if !r.Empty() {
			dst = append(dst, r)
		}
	}
	return dst
}
