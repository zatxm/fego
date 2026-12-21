package ui

import (
	"image"
	"math"
	"time"
)

type pixelScroll struct {
	element            *Element
	rect, full         image.Rectangle
	dy                 int
	eraseRow, selected int
	start              float32
	copyThumb          bool
	oldCaret, newCaret image.Rectangle
}

func (v *view) caretPixelRect(e *Element) image.Rectangle {
	if v.focused != e || e.cursor != e.anchor || e.kind != kEditor {
		return image.Rectangle{}
	}
	cx, cy := v.caretPosition(e, v.inputInner(e))
	return v.inputCaretRect(e, cx, cy).pixels(v.scale).Inset(-1)
}

func (v *view) scrollRows(e *Element, next float32) {
	old := e.scroll
	if old == next {
		return
	}
	v.cursorDirty = true
	previous := v.scrolling
	coalescing := previous != nil && previous.element == e
	clean := !v.needsLayout && (len(v.dirty) == 0 || coalescing) && !v.size.Empty()
	if e.kind == kVirtualList {
		l := e.virtual
		anchorIdx, anchorOldY := -1, float32(0)
		for _, row := range e.children {
			if row.rect.W > 0 && row.rect.Y+row.rect.H > e.rect.Y && row.rect.Y < e.rect.Y+e.rect.H {
				anchorIdx, anchorOldY = int(row.rowIndex), row.rect.Y
				break
			}
		}
		e.scroll = next
		l.layout(v, e.innerRect(), e.clip, v.needsLayout)
		v.invalidate(e, false)
		if !clean || len(l.options.Headers) != 0 || v.theme.Surface.A != 255 ||
			v.dialog != nil || v.popup != nil || v.popover.content != nil || v.toastCount != 0 || v.tip.shown ||
			anchorIdx < 0 || !scrollCopySafeChildren(e) {
			return
		}
		anchorRow := l.rows[anchorIdx]
		if anchorRow == nil || anchorRow.rect.W <= 0 {
			return
		}
		delta := (anchorRow.rect.Y - anchorOldY) * v.scale
		if frac, _ := math.Frexp(float64(v.scale)); frac != .5 || math.IsNaN(float64(delta)) || math.IsInf(float64(delta), 0) || delta != float32(math.Round(float64(delta))) {
			return
		}
		margin := int(math.Ceil(float64(max(0, e.style.radius)*v.scale))) + 2
		r := e.rect.pixels(v.scale)
		if l.options.ScrollbarLeft {
			r.Min.X = max(r.Min.X+margin, int(math.Ceil(float64((e.rect.X+9)*v.scale))))
			r.Max.X -= margin
		} else {
			r.Min.X += margin
			r.Max.X = min(r.Max.X-margin, int(math.Floor(float64((e.rect.X+e.rect.W-9)*v.scale))))
		}
		r.Min.Y += margin
		r.Max.Y -= margin
		r = r.Intersect(e.clip.pixels(v.scale)).Intersect(v.size)
		if coalescing {
			if r != previous.rect {
				return
			}
			delta += float32(previous.dy)
		}
		if r.Empty() || math.Abs(float64(delta)) >= float64(r.Dy()) || delta == 0 {
			return
		}
		for child := e; child.parent != nil; child = child.parent {
			for _, sibling := range child.parent.children {
				if sibling != child && !sibling.has(flagHidden) && sibling.clip.pixels(v.scale).Inset(-sibling.paintPadding(v.scale)).Overlaps(r) {
					return
				}
			}
		}
		v.scrollState = pixelScroll{element: e, rect: r, full: v.dirty[0], dy: int(delta), eraseRow: -1}
		v.scrolling = &v.scrollState
		return
	}
	eraseRow := -1
	start, selected := old, e.selected
	var oldCaret, newCaret image.Rectangle
	if coalescing {
		eraseRow = previous.eraseRow
		start, selected = previous.start, previous.selected
		oldCaret = previous.oldCaret
	} else if v.focused == e && e.kind == kEditor {
		oldCaret = v.caretPixelRect(e)
	}
	if e == v.hover && v.hoveredRow >= 0 {
		if v.hoveredRow != e.selected {
			eraseRow = v.hoveredRow
		}
		v.hoveredRow = -1
	}
	e.scroll = next
	localLayout := clean && e.has(flagScrollable) && len(e.children) == 1 && !e.children[0].has(flagHidden)
	exactShift := true
	if localLayout {
		s := &e.style
		inner := Rect{e.rect.X + s.padding[3], e.rect.Y + s.padding[0], max(0, e.rect.W-s.padding[1]-s.padding[3]), max(0, e.rect.H-s.padding[0]-s.padding[2])}
		exactShift = (inner.Y-next)-e.children[0].rect.Y == old-next
		e.children[0].layoutY = -next
		v.moveLayout(e.children[0], inner.Y-next, e.clip.intersect(inner))
	}
	v.invalidate(e, e.has(flagScrollable) && !localLayout)
	editor := e.kind == kEditor && v.preedit == "" && v.theme.Raised.A == 255 && !(v.focused == e && e.cursor != e.anchor)
	if editor && v.focused == e {
		newCaret = v.caretPixelRect(e)
	}
	opaque := (e.rowCount() > 0 || editor) && v.theme.Surface.A == 255
	if localLayout {
		if v.scrollCheck != e {
			v.scrollCheck = e
			v.scrollCopyOK = scrollCopySafe(e)
		}
		opaque = exactShift && (e.style.has(styleBgSet) && e.style.bg.A == 255 || e == v.root && v.theme.Background.A == 255) && v.scrollCopyOK
	}
	if !clean || !opaque || v.dialog != nil || v.popup != nil || v.popover.content != nil || v.toastCount != 0 || v.tip.shown {
		return
	}
	delta := (old - next) * v.scale
	if e.rowCount() > 0 {
		// Rows move by whole device pixels within one anchor's frame.
		a0, o0 := e.rowFrame(old, v.scale)
		a1, o1 := e.rowFrame(next, v.scale)
		if a0 != a1 || math.IsNaN(float64(next)) || math.IsInf(float64(next), 0) {
			return
		}
		delta = float32(o0 - o1)
	} else if frac, _ := math.Frexp(float64(v.scale)); frac != .5 || math.IsNaN(float64(delta)) || math.IsInf(float64(delta), 0) || delta != float32(math.Round(float64(delta))) {
		// Other content scrolls by logical coordinates. Only a power-of-two
		// scale maps an exact logical shift to an exact device shift; at other
		// scales glyphs near a half pixel can round differently after a copy.
		return
	}
	// Keep rounded edges, fixed headers and the scrollbar out of the copied area.
	margin := int(math.Ceil(float64(max(0, e.style.radius)*v.scale))) + 2
	r := e.rect.pixels(v.scale)
	r.Min.X = int(math.Ceil(float64(e.rect.X * v.scale)))
	r.Max.X = min(r.Max.X, int(math.Floor(float64((e.rect.X+e.rect.W-9)*v.scale))))
	copyThumb := false
	if e.rowCount() > 0 {
		// Keep rounded corners in narrow side bands instead of repainting
		// full-width margins above and below the copied rows.
		flat := e.style.radius == 0 || (e == v.root && v.theme.Background == v.theme.Surface &&
			e.style.tone == standardTone && !e.style.has(styleCard) && !e.style.has(styleBgSet) && !e.style.has(styleBorderSet) &&
			!(v.focusVisible && v.focused == e))
		if !flat {
			r.Min.X += margin
			r.Max.X = min(r.Max.X, int(math.Floor(float64((e.rect.X+e.rect.W)*v.scale)))-margin)
		} else if e.rect.H-e.headerHeight() >= 24 {
			// The thumb is the only moving overlay. Repaint just its old and
			// new positions after copying the otherwise opaque row surface.
			r.Max.X = int(math.Floor(float64((e.rect.X + e.rect.W) * v.scale)))
			copyThumb = true
		}
		r.Min.Y = int(math.Ceil(float64((e.rect.Y + e.headerHeight()) * v.scale)))
		r.Max.Y = int(math.Floor(float64((e.rect.Y + e.rect.H) * v.scale)))
	} else {
		r.Min.Y += margin
		r.Max.Y -= margin
	}
	if editor {
		inner := v.inputInner(e)
		scrolling := Rect{e.rect.X + 4, inner.Y, inner.W + 48, inner.H}
		r = r.Intersect(scrolling.pixels(v.scale))
	}
	r = r.Intersect(e.clip.pixels(v.scale)).Intersect(v.size)
	if coalescing {
		if r != previous.rect {
			return
		}
		delta += float32(previous.dy)
	}
	if r.Empty() || math.Abs(float64(delta)) >= float64(r.Dy()) || delta == 0 {
		return
	}
	for child := e; child.parent != nil; child = child.parent {
		for _, sibling := range child.parent.children {
			if sibling != child && !sibling.has(flagHidden) && sibling.clip.pixels(v.scale).Inset(-sibling.paintPadding(v.scale)).Overlaps(r) {
				return
			}
		}
	}
	full := v.dirty[0]
	if header := e.headerHeight(); header > 0 {
		// The fixed header did not scroll. Excluding it keeps paint/upload bands
		// sized for the exposed body strips instead of the entire header.
		full.Min.Y = max(full.Min.Y, int(math.Floor(float64((e.rect.Y+header)*v.scale))))
	}
	v.scrollState = pixelScroll{element: e, rect: r, full: full, dy: int(delta), eraseRow: eraseRow, selected: selected, start: start, copyThumb: copyThumb, oldCaret: oldCaret, newCaret: newCaret}
	v.scrolling = &v.scrollState
}

func scrollCopySafeChildren(e *Element) bool {
	for _, child := range e.children {
		if !child.has(flagHidden) && !scrollCopySafe(child) {
			return false
		}
	}
	return true
}

func scrollCopySafe(e *Element) bool {
	// Custom canvas callbacks may depend on absolute layout coordinates.
	if e.kind == kCanvas || e.kind == kVirtualList {
		return false
	}
	return scrollCopySafeChildren(e)
}

type flingState struct {
	element  *Element
	velocity float32
	sampleAt time.Time
	lastTick time.Time
	cancel   func()
}

func (v *view) stopFling() {
	if v.fling.cancel != nil {
		v.fling.cancel()
	}
	v.fling = flingState{}
}

func (v *view) sampleFling(e *Element, delta float32) {
	now := time.Now()
	if v.fling.cancel != nil {
		v.fling.cancel()
		v.fling.cancel = nil
	}
	if v.fling.element == e && !v.fling.sampleAt.IsZero() {
		dt := float32(now.Sub(v.fling.sampleAt).Seconds())
		if dt > 0 && dt < .15 {
			inst := max(-8000, min(8000, delta/dt))
			if v.fling.velocity == 0 {
				v.fling.velocity = inst
			} else {
				v.fling.velocity = v.fling.velocity*.4 + inst*.6
			}
		} else if dt >= .15 {
			v.fling.velocity = 0
		}
	} else {
		v.fling.element = e
		v.fling.velocity = 0
	}
	v.fling.sampleAt = now
}

func (v *view) startFling() {
	target := v.fling.element
	if target == nil || target.view != v || math.Abs(float64(v.fling.velocity)) < 60 {
		v.stopFling()
		return
	}
	v.fling.lastTick = time.Now()
	const decayRate = 5.0
	step := func(now time.Time) bool {
		if v.fling.element != target || target.view != v {
			v.stopFling()
			return false
		}
		dt := now.Sub(v.fling.lastTick).Seconds()
		if dt <= 0 {
			dt = 1.0 / 60.0
		} else if dt > .05 {
			dt = .05
		}
		decay := math.Exp(-decayRate * dt)
		dy := v.fling.velocity * float32((1-decay)/decayRate)
		next := max(0, min(target.maxScroll(), target.scroll+dy))
		v.fling.velocity *= float32(decay)
		v.fling.lastTick = now
		v.scrollRows(target, next)
		if next <= 0 || next >= target.maxScroll() || math.Abs(float64(v.fling.velocity)) < 20 {
			v.stopFling()
			return false
		}
		return true
	}
	if fc, ok := v.host.(frameClock); ok {
		v.fling.cancel = fc.OnFrame(func(now time.Time) {
			step(now)
		})
	} else if clock, ok := v.host.(animationClock); ok {
		var schedule func()
		schedule = func() {
			v.fling.cancel = clock.After(16*time.Millisecond, func() {
				if step(time.Now()) {
					schedule()
				}
			})
		}
		schedule()
	}
}

// copy handles overlapping rows; copy bottom first when moving pixels downward.
func movePixels(img *image.RGBA, r image.Rectangle, dy int) image.Rectangle {
	dst := r.Intersect(r.Add(image.Pt(0, dy)))
	if dst.Empty() || dy == 0 {
		return dst
	}
	w := dst.Dx() * 4
	start, stepBytes := dst.Min.Y, img.Stride
	if dy > 0 {
		start, stepBytes = dst.Max.Y-1, -img.Stride
	}
	d := img.PixOffset(dst.Min.X, start)
	s := img.PixOffset(dst.Min.X, start-dy)
	for range dst.Dy() {
		copy(img.Pix[d:d+w], img.Pix[s:s+w])
		d += stepBytes
		s += stepBytes
	}
	return dst
}
