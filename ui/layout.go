package ui

func (v *view) measure(e *Element) (w, h float32) {
	if e.has(flagHidden) {
		return
	}
	if v.inLayout && v.layoutGen != 0 && e.measureGen == v.layoutGen {
		return e.measureW, e.measureH
	}
	s := &e.style
	font := v.font(e)
	switch e.kind {
	case kBox, kVirtualRow:
		visible := 0
		var rowH float32
		for _, c := range e.children {
			if c.has(flagHidden) {
				continue
			}
			cw, ch := v.measure(c)
			switch s.dir {
			case stacked:
				w, h = max(w, cw), max(h, ch)
			case horizontal:
				w += cw
				h = max(h, ch)
			case grid:
				w = max(w, cw)
				rowH = max(rowH, ch)
			default:
				w = max(w, cw)
				h += ch
			}
			visible++
		}
		if visible > 0 && s.dir != stacked {
			switch s.dir {
			case horizontal:
				w += float32(visible-1) * s.gap
			case grid:
				cols := min(int(s.columns), visible)
				rows := (visible + cols - 1) / cols
				w = w*float32(cols) + s.gap*float32(cols-1)
				h = rowH*float32(rows) + s.gap*float32(rows-1)
			default:
				h += float32(visible-1) * s.gap
			}
		}
	case kText:
		label := v.labelText(e)
		w, h = v.text.Measure(label, font, s.has(styleBold))
		if label != "" && v.scale > 0 && v.scale != 1 && !e.has(flagPlainMarkdown) {
			// Match the glyph advances used to paint at the window's scale.
			// Leave one device pixel for rasterization at fractional positions.
			advance, _ := v.text.Measure(label, font*v.scale, s.has(styleBold))
			w = (advance + 1) / v.scale
		}
	case kRichText:
		if rw := e.richWrap; rw != nil && rw.width > 0 {
			w, h = rw.width, rw.height
			break
		}
		for _, sp := range e.spans {
			sw, sh := v.text.Measure(sp.Text, font, sp.Bold || s.has(styleBold))
			w += sw
			h = max(h, sh)
		}
	case kButton:
		if e.pagination != 0 {
			w, h = pageButtonSize, pageButtonSize
			switch e.pagination {
			case pageJump:
				w = pageEntryWidth(e.count, font)
			case pageNumber:
				w = max(w, float32(len(e.text))*font*.66+12)
			}
			break
		}
		w, h = v.text.Measure(e.text, font, s.has(styleBold))
		w += e.style.button.inset() * 2
		if e.style.icon != noIcon && e.text != "" {
			w += 20
		}
		h = max(h+12, 36)
	case kCheck, kRadio:
		w, h = v.text.Measure(e.text, font, s.has(styleBold))
		w += 24
		h = max(28, h)
	case kSwitch:
		w, h = v.text.Measure(e.text, font, s.has(styleBold))
		w += switchTrackWidth + 10
		h = max(30, h)
	case kInput, kEditor:
		w = 220
		h = 36
		if e.multiline {
			h = 120
		} else if e.pagination == pageEntry {
			w = pageEntryWidth(e.count, font)
		}
	case kSelect:
		w = 180
		h = 36
	case kSlider:
		w = 200
		h = 32
	case kProgress:
		w = 180
		h = 8
	case kSeparator:
		w = 1
		h = 1
	case kList, kTable, kTree, kVirtualList:
		w = 280
		h = 240
	case kImage:
		if e.bitmap != nil {
			b := e.bitmap.Bounds()
			w, h = float32(b.Dx()), float32(b.Dy())
		}
	case kCanvas:
		w, h = 100, 100
	}
	if e.captionControl() != nil {
		// Leave room between the small caption and the editable text.
		h = max(h, 42) + floatingLabelInset
	}
	w += s.padding[1] + s.padding[3]
	h += s.padding[0] + s.padding[2]
	if e.has(flagScrollable) {
		h = 240
	}
	if s.w > 0 {
		w = s.w
	}
	if s.h > 0 {
		h = s.h
	}
	w = max(w, s.minW)
	h = max(h, s.minH)
	if s.maxW > 0 {
		w = min(w, s.maxW)
	}
	if s.maxH > 0 {
		h = min(h, s.maxH)
	}
	if v.inLayout && v.layoutGen != 0 {
		e.measureGen, e.measureW, e.measureH = v.layoutGen, w, h
	}
	return
}

func (e *Element) innerRect() Rect {
	r, padding := e.rect, e.style.padding
	if e.style.tone == groupSurface && e.captionControl() != nil {
		r = floatingFrame(r)
	}
	return Rect{r.X + padding[3], r.Y + padding[0], max(0, r.W-padding[1]-padding[3]), max(0, r.H-padding[0]-padding[2])}
}

func (v *view) layout(e *Element, r, clip Rect) {
	e.rect = r
	e.clip = r.intersect(clip)
	if e.has(flagHidden) {
		e.rect = Rect{}
		return
	}
	if e.wrap != nil {
		v.reflowLabel(e, r.W)
	} else if e.richWrap != nil {
		v.reflowRich(e, r.W)
	}
	if e.inputWrap != nil {
		e.scroll = min(e.scroll, e.maxScroll())
	}
	s := &e.style
	inner := e.innerRect()
	if e.kind == kVirtualList {
		e.virtual.layout(v, inner, clip, true)
		return
	}
	if e.kind != kBox && e.kind != kVirtualRow {
		return
	}
	if e.pagination == pageBar {
		v.layoutPagination(e, inner, clip)
		return
	}
	if s.has(styleClip) {
		clip = clip.intersect(r)
	}
	count := 0
	for _, c := range e.children {
		if !c.has(flagHidden) {
			count++
		}
	}
	if count == 0 {
		if e.has(flagScrollable) {
			e.contentH = 0
			e.scroll = 0
		}
		return
	}
	if e.has(flagScrollable) {
		child := e.children[0]
		_, height := v.measure(child)
		e.contentH = max(inner.H, height)
		e.scroll = max(0, min(e.scroll, e.contentH-inner.H))
		child.layoutY = -e.scroll
		v.layout(child, Rect{inner.X, inner.Y + child.layoutY, inner.W, e.contentH}, clip.intersect(inner))
		return
	}
	if s.dir == stacked {
		for _, c := range e.children {
			if c.has(flagHidden) {
				c.rect = Rect{}
				continue
			}
			w, h := inner.W, inner.H
			if !c.style.has(styleFillW) || !c.style.has(styleFillH) {
				cw, ch := v.measure(c)
				if !c.style.has(styleFillW) {
					w = min(cw, w)
				}
				if !c.style.has(styleFillH) {
					h = min(ch, h)
				}
			}
			x := inner.X
			if s.align == End {
				x += inner.W - w
			} else if s.align == Center {
				x += (inner.W - w) / 2
			}
			c.layoutY = 0
			if s.justify == End {
				c.layoutY = inner.H - h
			} else if s.justify == Center {
				c.layoutY = (inner.H - h) / 2
			}
			v.layout(c, Rect{x, inner.Y + c.layoutY, w, h}, clip.intersect(inner))
		}
		return
	}
	if s.dir == grid {
		cols := min(int(s.columns), count)
		rows := (count + cols - 1) / cols
		cw := max(0, (inner.W-float32(cols-1)*s.gap)/float32(cols))
		var ch float32
		if s.has(styleFillH) {
			ch = max(0, (inner.H-float32(rows-1)*s.gap)/float32(rows))
		} else {
			for _, c := range e.children {
				if !c.has(flagHidden) {
					_, height := v.measure(c)
					ch = max(ch, height)
				}
			}
		}
		i := 0
		for _, c := range e.children {
			if !c.has(flagHidden) {
				c.layoutY = float32(i/cols) * (ch + s.gap)
				v.layout(c, Rect{inner.X + float32(i%cols)*(cw+s.gap), inner.Y + c.layoutY, cw, ch}, clip)
				i++
			}
		}
		return
	}
	horizontal := s.dir == horizontal
	main, cross := inner.H, inner.W
	if horizontal {
		main, cross = inner.W, inner.H
	}
	used, grow := float32(count-1)*s.gap, float32(0)
	for _, c := range e.children {
		if c.has(flagHidden) {
			continue
		}
		if weight := c.growth(horizontal); weight > 0 {
			grow += weight
		} else {
			cw, ch := v.measure(c)
			if horizontal {
				used += cw
			} else {
				used += ch
			}
		}
	}
	free := max(0, main-used)
	offset, gap := float32(0), s.gap
	if grow == 0 {
		switch s.justify {
		case Center:
			offset = free / 2
		case End:
			offset = free
		case SpaceBetween:
			if count > 1 {
				gap += free / float32(count-1)
			}
		}
	}
	for _, c := range e.children {
		if c.has(flagHidden) {
			c.rect = Rect{}
			continue
		}
		weight := c.growth(horizontal)
		fillCross := s.align == Stretch || (!horizontal && c.style.has(styleFillW)) || (horizontal && c.style.has(styleFillH))
		var cm, cc float32
		if weight == 0 || !fillCross {
			cw, ch := v.measure(c)
			cm, cc = ch, cw
			if horizontal {
				cm, cc = cw, ch
			}
		}
		if weight > 0 {
			cm = free * weight / grow
		}
		if fillCross {
			cc = cross
		}
		cc = min(cc, cross)
		co := float32(0)
		if s.align == Center {
			co = (cross - cc) / 2
		} else if s.align == End {
			co = cross - cc
		}
		c.layoutY = offset
		cr := Rect{inner.X + co, inner.Y + c.layoutY, max(0, cc), max(0, cm)}
		if horizontal {
			c.layoutY = co
			cr = Rect{inner.X + offset, inner.Y + c.layoutY, max(0, cm), max(0, cc)}
		}
		v.layout(c, cr, clip)
		offset += cm + gap
	}
}

// Clean scrolling changes positions and clips, not measured sizes or alignment.
func (v *view) moveLayout(e *Element, y float32, clip Rect) {
	if e.has(flagHidden) {
		e.rect = Rect{}
		return
	}
	e.rect.Y = y
	e.clip = e.rect.intersect(clip)
	if e.kind == kVirtualList {
		v.layout(e, e.rect, clip)
		return
	}
	if e.kind != kBox && e.kind != kVirtualRow {
		return
	}
	if e.pagination == pageBar {
		v.layout(e, e.rect, clip)
		return
	}
	s := &e.style
	inner := e.innerRect()
	if s.has(styleClip) {
		clip = clip.intersect(e.rect)
	}
	if e.has(flagScrollable) {
		if len(e.children) != 0 {
			child := e.children[0]
			v.moveLayout(child, inner.Y+child.layoutY, clip.intersect(inner))
		}
		return
	}
	if e.kind == kVirtualRow || s.dir == stacked {
		clip = clip.intersect(inner)
	}
	for _, c := range e.children {
		v.moveLayout(c, inner.Y+c.layoutY, clip)
	}
}

func (e *Element) growth(horizontal bool) float32 {
	if e.style.grow > 0 {
		return e.style.grow
	}
	if (horizontal && e.style.has(styleFillW)) || (!horizontal && e.style.has(styleFillH)) {
		return 1
	}
	return 0
}

func (v *view) font(e *Element) float32 {
	if e.style.font > 0 {
		return e.style.font
	}
	return v.theme.FontSize
}
func (e *Element) rowCount() int {
	switch e.kind {
	case kList:
		return e.count
	case kTable:
		return len(e.rows)
	case kTree:
		return len(e.visibleTree)
	}
	return 0
}
func (e *Element) rowHeight() float32 {
	if e.kind == kTable {
		return 42
	}
	if e.style.tone == commandSurface || e.style.tone == suggestionSurface {
		return 32
	}
	return 36
}
func (e *Element) headerHeight() float32 {
	if e.kind == kTable {
		return 40
	}
	return 0
}
func (e *Element) maxScroll() float32 {
	if e.inputWrap != nil && e.inputWrap.fitContent {
		return 0
	}
	if e.kind == kVirtualList {
		return max(0, float32(e.virtual.top(e.virtual.options.Count))-e.rect.H+e.style.padding[0]+e.style.padding[2])
	}
	if e.has(flagScrollable) {
		return max(0, e.contentH-e.rect.H+e.style.padding[0]+e.style.padding[2])
	}
	if e.kind == kInput || e.kind == kEditor {
		font := float32(14)
		if e.view != nil {
			font = e.view.font(e)
		}
		lineH := font * 1.5
		if e.view != nil {
			lineH = e.view.inputLineHeight(font)
		}
		lines := 1
		if e.kind == kEditor {
			lines = e.sourceIndex().visibleCount()
		} else if e.inputWrap != nil && e.view != nil {
			lines = len(e.view.inputVisualLines(e, e.view.inputInner(e).W, font))
		} else if e.multiline {
			lines = e.sourceIndex().count
		} else {
			lines = 1
		}
		height := e.rect.H
		if e.floatingLabel != "" && e.captionControl() != nil {
			height = floatingFrame(e.rect).H
		}
		return max(0, float32(lines)*lineH-height+20)
	}
	return max(0, float32(e.rowCount())*e.rowHeight()-e.rect.H+e.headerHeight())
}
