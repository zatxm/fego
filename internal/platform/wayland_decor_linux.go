//go:build linux && !android && (amd64 || arm64)

package platform

import (
	"image"
	"image/color"
	"image/draw"
	"math"

	fonttext "github.com/zatxm/fego/v26/internal/text"
	imagedraw "golang.org/x/image/draw"
)

const (
	wlTitleHeight  = 34
	wlResizeBorder = 5
	wlCornerRadius = 10
	wlTitleButton  = 38
	decorOutside   = -7 - iota
	decorTitle
	decorContent
	decorMinimize
	decorMaximize
	decorClose
)

type waylandDecorDamage uint8

const (
	decorClean waylandDecorDamage = iota
	decorHeader
	decorFull
)

func (w *waylandWindow) dirtyHeader() {
	if w.serverDecor {
		return
	}
	if !w.shownFrame {
		w.decorDirty = decorFull
	} else if w.decorDirty == decorClean {
		w.decorDirty = decorHeader
	}
}

func (w *waylandWindow) ClientDecorations() bool { return !w.serverDecor }

func (w *waylandWindow) insets() (side, top, bottom int) {
	if w.serverDecor {
		return 0, 0, 0
	}
	if w.maximized || w.tiled {
		return 0, wlTitleHeight, 0
	}
	return wlResizeBorder, wlResizeBorder + wlTitleHeight, wlResizeBorder
}

func (w *waylandWindow) cornerRadius() int {
	if w.serverDecor || w.maximized || w.tiled {
		return 0
	}
	return min(wlCornerRadius, w.logical.X/2)
}

func (w *waylandWindow) decorHit(x, y float32) int {
	if x < 0 || y < 0 || x >= float32(w.logical.X) || y >= float32(w.logical.Y) {
		return decorOutside
	}
	side, top, bottom := w.insets()
	if top == 0 {
		return decorContent
	}
	edge := 0
	if x < float32(side) {
		edge |= xdgToplevelResizeEdgeLeft
	}
	if x >= float32(w.logical.X-side) {
		edge |= xdgToplevelResizeEdgeRight
	}
	if y < float32(side) {
		edge |= xdgToplevelResizeEdgeTop
	}
	if y >= float32(w.logical.Y-bottom) {
		edge |= xdgToplevelResizeEdgeBottom
	}
	if edge != 0 {
		return edge
	}
	if y >= float32(top) {
		return decorContent
	}
	x = float32(w.logical.X-side) - x
	switch {
	case x <= wlTitleButton:
		return decorClose
	case x <= 2*wlTitleButton:
		return decorMaximize
	case x <= 3*wlTitleButton:
		return decorMinimize
	default:
		return decorTitle
	}
}

func (w *waylandWindow) decorMotion(x, y float32) bool {
	hit := w.decorHit(x, y)
	if hit != w.decorHover {
		if hit <= decorMinimize || w.decorHover <= decorMinimize {
			w.dirtyHeader()
		}
		w.decorHover = hit
	}
	cursor := w.cursor
	switch hit {
	case xdgToplevelResizeEdgeLeft, xdgToplevelResizeEdgeRight:
		cursor = "ew-resize"
	case xdgToplevelResizeEdgeTop, xdgToplevelResizeEdgeBottom:
		cursor = "ns-resize"
	case xdgToplevelResizeEdgeTopLeft, xdgToplevelResizeEdgeBottomRight:
		cursor = "nwse-resize"
	case xdgToplevelResizeEdgeTopRight, xdgToplevelResizeEdgeBottomLeft:
		cursor = "nesw-resize"
	case decorContent:
	default:
		cursor = "default"
	}
	w.b.input.setCursor(w, cursor)
	return hit != decorContent
}

func (w *waylandWindow) decorButton(x, y float32, button int, down bool, serial, when uint32) bool {
	hit := w.decorHit(x, y)
	if !down && w.decorPressed != 0 {
		pressed := w.decorPressed
		w.decorPressed = 0
		w.dirtyHeader()
		if pressed == hit && button == 1 {
			switch hit {
			case decorClose:
				w.emit(Event{Kind: Close})
			case decorMaximize:
				w.SetMaximized(!w.maximized)
			case decorMinimize:
				wlRequest(w.top, xdgToplevelSetMinimized)
			}
		}
		return true
	}
	if hit == decorContent {
		return false
	}
	if !down || hit == decorOutside {
		return true
	}
	if hit == decorTitle && button == 3 {
		wlRequest(w.top, xdgToplevelShowWindowMenu, w.b.seat, uintptr(serial), uintptr(int(x)), uintptr(int(y)))
		return true
	}
	if button != 1 {
		return true
	}
	switch {
	case hit > 0:
		wlRequest(w.top, xdgToplevelResize, w.b.seat, uintptr(serial), uintptr(hit))
	case hit == decorTitle:
		dx, dy := x-w.lastTitleX, y-w.lastTitleY
		if w.lastTitleClick != 0 && when-w.lastTitleClick <= 350 && dx*dx+dy*dy <= 36 {
			w.SetMaximized(!w.maximized)
			w.lastTitleClick = 0
		} else {
			w.lastTitleClick, w.lastTitleX, w.lastTitleY = when, x, y
			wlRequest(w.top, xdgToplevelMove, w.b.seat, uintptr(serial))
		}
	default:
		w.decorPressed = hit
		w.dirtyHeader()
	}
	return true
}

func (w *waylandWindow) SetDecorationColors(surface, text, muted, border, hover color.RGBA) {
	c := [5]color.RGBA{surface, text, muted, border, hover}
	if w.decorColors != c {
		w.decorColors = c
		w.decorDirty = decorFull
	}
}

func (w *waylandWindow) paintDecorPixels(dst *image.RGBA) {
	if w.serverDecor {
		return
	}
	l, t, _ := w.insets()
	s := func(n int) int { return waylandPixels(n, w.scale) }
	header := w.offset.Y
	border, surface, fg, hover := color.RGBA{229, 229, 229, 255}, color.RGBA{250, 250, 250, 255}, color.RGBA{23, 23, 23, 255}, color.RGBA{229, 229, 229, 255}
	if theme := w.decorColors; theme[0].A != 0 {
		surface, fg, border, hover = theme[0], theme[1], theme[3], theme[4]
		if !w.activated {
			fg = theme[2]
		}
	} else if !w.activated {
		fg = color.RGBA{115, 115, 115, 255}
	}
	fill := func(r image.Rectangle, c color.RGBA) {
		if r.Overlaps(dst.Rect) {
			draw.Draw(dst, r, image.NewUniform(c), image.Point{}, draw.Src)
		}
	}
	width, height := w.pixels.X, w.pixels.Y
	for _, r := range w.decorBands() {
		fill(r, surface)
	}
	fill(image.Rect(0, header-1, width, header), border)
	if l != 0 {
		// Keep the resize hit area wider than the visible outline.
		line := max(1, s(1))
		fill(image.Rect(0, 0, width, line), border)
		fill(image.Rect(0, line, line, height-line), border)
		fill(image.Rect(width-line, line, width, height-line), border)
		fill(image.Rect(0, height-line, width, height), border)
		paintWaylandTopCorners(dst, width, min(width/2, s(w.cornerRadius())), line, surface, border)
	}
	if dst.Rect.Min.Y >= header {
		return
	}
	right := w.logical.X - l
	mid := float64(s((t + l) / 2))
	for idx, hit := range []int{decorClose, decorMaximize, decorMinimize} {
		left := right - (idx+1)*wlTitleButton
		r := image.Rect(s(left+3), s(l+3), s(left+wlTitleButton-3), header-s(3))
		if w.decorHover == hit || w.decorPressed == hit {
			fill(r, hover)
		}
		x, y, d := s(left+wlTitleButton/2), int(math.Round(mid)), max(3, s(5))
		switch hit {
		case decorClose:
			for offset := -d; offset <= d; offset++ {
				for _, p := range []image.Point{{X: x + offset, Y: y + offset}, {X: x + offset, Y: y - offset}} {
					if p.In(dst.Rect) {
						dst.SetRGBA(p.X, p.Y, fg)
					}
				}
			}
		case decorMaximize:
			if w.maximized {
				fill(image.Rect(x-d+2, y-d-1, x+d+2, y+d-1), fg)
				fill(image.Rect(x-d+3, y-d, x+d+1, y+d-2), surface)
			}
			fill(image.Rect(x-d, y-d, x+d, y+d), fg)
			fill(image.Rect(x-d+1, y-d+1, x+d-1, y+d-1), surface)
		case decorMinimize:
			fill(image.Rect(x-d, y+d-1, x+d, y+d), fg)
		}
	}
	left := s(l + 10)
	clip := image.Rectangle{Min: image.Pt(left, s(l)), Max: image.Pt(s(right-3*wlTitleButton), header)}.Intersect(dst.Rect)
	if w.titleIcon != nil {
		side := max(1, s(20))
		if w.titleIconRaster == nil || w.titleIconRaster.Bounds().Dx() != side {
			w.titleIconRaster = image.NewRGBA(image.Rect(0, 0, side, side))
			src := w.titleIcon.Bounds()
			longest := max(src.Dx(), src.Dy())
			width, height := max(1, side*src.Dx()/longest), max(1, side*src.Dy()/longest)
			pos := image.Pt((side-width)/2, (side-height)/2)
			imagedraw.ApproxBiLinear.Scale(w.titleIconRaster, image.Rect(0, 0, width, height).Add(pos), w.titleIcon, src, draw.Src, nil)
		}
		y := int(mid) - side/2
		icon := image.Rect(left, y, left+side, y+side)
		bounds := icon.Intersect(clip)
		draw.Draw(dst, bounds, w.titleIconRaster, bounds.Min.Sub(icon.Min), draw.Over)
		clip.Min.X = max(clip.Min.X, icon.Max.X+s(7))
	}
	if w.title != "" && !clip.Empty() {
		if w.b.decorFont == nil {
			w.b.decorFont = fonttext.New()
		}
		size := float32(13) * float32(w.scale) / 120
		y := float32(s(l)) + (float32(header-s(l))-w.b.decorFont.LineHeight(size, false))/2
		w.b.decorFont.Draw(dst, clip, w.title, float32(clip.Min.X), y, size, fg, false)
	}
}

func paintWaylandTopCorners(dst *image.RGBA, width, radius, line int, surface, border color.RGBA) {
	for y := max(0, dst.Rect.Min.Y); y < min(radius, dst.Rect.Max.Y); y++ {
		dy := float64(radius-y) - .5
		for x := 0; x < radius; x++ {
			dx := float64(radius-x) - .5
			edge := float64(radius) + .5 - math.Sqrt(dx*dx+dy*dy)
			outer := min(1, max(0, edge))
			inner := min(1, max(0, edge-float64(line)))
			stroke := outer - inner
			c := color.RGBA{
				R: uint8(float64(surface.R)*inner + float64(border.R)*stroke + .5),
				G: uint8(float64(surface.G)*inner + float64(border.G)*stroke + .5),
				B: uint8(float64(surface.B)*inner + float64(border.B)*stroke + .5),
				A: uint8(255*outer + .5),
			}
			dst.SetRGBA(x, y, c)
			dst.SetRGBA(width-1-x, y, c)
		}
	}
}

func (w *waylandWindow) decorBands() [4]image.Rectangle {
	if w.serverDecor {
		return [4]image.Rectangle{}
	}
	width, height := w.pixels.X, w.pixels.Y
	header := w.offset.Y
	top := image.Rect(0, 0, width, header)
	if w.decorDirty == decorHeader {
		return [4]image.Rectangle{top}
	}
	l, _, b := w.insets()
	side, bottom := waylandPixels(l, w.scale), waylandPixels(b, w.scale)
	return [4]image.Rectangle{top, image.Rect(0, header, side, height), image.Rect(width-side, header, width, height), image.Rect(side, height-bottom, width-side, height)}
}

func (w *waylandWindow) paintDecor(dst *image.RGBA) {
	bands := w.decorBands()
	if w.decorDirty == decorHeader {
		// Clip the vertical outline as well as the titlebar background.
		dst = dst.SubImage(bands[0]).(*image.RGBA)
	}
	w.paintDecorPixels(dst)
	for _, r := range bands {
		if !w.b.shmRGBA {
			for y := r.Min.Y; y < r.Max.Y; y++ {
				row := dst.Pix[dst.PixOffset(r.Min.X, y):dst.PixOffset(r.Max.X, y)]
				// ARGB needs red and blue swapped while keeping the corner alpha.
				for x := 0; x < len(row); x += 4 {
					row[x], row[x+2] = row[x+2], row[x]
				}
			}
		}
		w.changed.add(r)
	}
}
