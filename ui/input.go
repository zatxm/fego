package ui

import (
	"image"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zatxm/fego/v26"
)

type inputClick struct {
	field     *Element
	at        time.Time
	x, y      float32
	released  bool
	selectAll bool
}

func (click inputClick) near(x, y float32) bool {
	dx, dy := x-click.x, y-click.y
	return dx*dx+dy*dy <= 36
}

func (v *view) trackInputClick(e *Element, x, y float32, extend bool) {
	if e.multiline || extend {
		v.inputClick = inputClick{}
		return
	}
	previous := v.inputClick
	now := time.Now()
	double := previous.field == e && previous.released && previous.near(x, y) && now.Sub(previous.at) <= 450*time.Millisecond
	v.inputClick = inputClick{field: e, at: now, x: x, y: y, selectAll: double}
}

func (v *view) forget(subtree *Element) {
	inside := func(e *Element) bool {
		for ; e != nil; e = e.parent {
			if e == subtree {
				return true
			}
		}
		return false
	}
	if inside(v.focused) {
		v.focus(nil)
	}
	if inside(v.pressed) {
		v.pressed = nil
	}
	if inside(v.scrollDrag) {
		v.scrollDrag = nil
	}
	if inside(v.hover) {
		v.hover = nil
		v.hoveredRow = -1
		v.cursorDirty = true
	}
	if inside(v.tip.target) {
		v.dismissTip()
		v.tip.target = nil
	}
	if v.popup != nil && inside(v.popup.owner) {
		v.closePopup()
	}
	if v.popover.owner != nil && inside(v.popover.owner) {
		v.closePopover()
	}
	if inside(v.fling.element) {
		v.stopFling()
	}
}

func (e *Element) interactive() bool {
	switch e.kind {
	case kButton, kInput, kEditor, kCheck, kRadio, kSwitch, kSlider, kSelect, kList, kTable, kTree, kVirtualList:
		return true
	case kVirtualRow:
		return e.parent != nil && e.parent.virtual.selectable(int(e.rowIndex))
	}
	return e.has(flagSelectableText|flagMarkdownTarget) || e.onClick != nil || e.onLink != nil || e.onPoint != nil
}
func hit(e *Element, x, y float32) *Element {
	if target := pointerTarget(e, x, y); target != nil && !target.has(flagDisabled) {
		return target
	}
	return nil
}

func pointerTarget(e *Element, x, y float32) *Element {
	if e.has(flagHidden) || !e.clip.contains(x, y) {
		return nil
	}
	if e.has(flagDisabled) && e.rect.contains(x, y) {
		return e // A disabled child blocks its clickable parent at this position.
	}
	for i := len(e.children) - 1; i >= 0; i-- {
		if c := pointerTarget(e.children[i], x, y); c != nil {
			return c
		}
	}
	if e.style.tone == groupSurface {
		if c := e.captionControl(); c != nil && !c.has(flagDisabled) && y < floatingFrame(e.rect).Y {
			return c
		}
	}
	if e.interactive() && e.rect.contains(x, y) {
		return e
	}
	return nil
}
func scrollHit(e *Element, x, y float32) *Element {
	if e.has(flagHidden) || e.has(flagDisabled) || !e.clip.contains(x, y) {
		return nil
	}
	for i := len(e.children) - 1; i >= 0; i-- {
		if child := scrollHit(e.children[i], x, y); child != nil {
			return child
		}
	}
	if e.has(flagScrollable) || e.kind == kList || e.kind == kTable || e.kind == kTree || e.kind == kVirtualList || e.multiline {
		return e
	}
	return nil
}
func elementCursor(e *Element) string {
	if e == nil || e.kind == kVirtualList && e.onClick == nil {
		return "default"
	}
	if e.kind == kInput || e.kind == kEditor || e.has(flagSelectableText) {
		return "text"
	}
	return "pointer"
}

func (v *view) setPointerCursor(name string) {
	if name != v.pointerCursor {
		v.host.SetCursor(name)
		v.pointerCursor = name
	}
}

// Recheck the saved pointer after a control, menu or its geometry changes in place.
func (v *view) refreshPointerCursor() {
	if !v.pointerKnown {
		return
	}
	x, y := v.pointerX, v.pointerY
	if p := v.popup; p != nil {
		v.setPointerCursor(p.cursorAt(x, y))
		return
	}
	root := v.root
	if v.dialog != nil {
		root = v.dialog
	}
	root = v.popoverRoot(root, fego.Event{Kind: fego.PointerMove}, x, y)
	if v.dialog == nil {
		if action := v.toastButton(); action != nil && action.clip.contains(x, y) {
			root = action
		}
	}
	v.setPointerCursor(elementCursor(hit(root, x, y)))
}

func (v *view) input(ev fego.Event) {
	scale := v.scale
	if scale <= 0 {
		scale = 1
	}
	x, y := ev.X/scale, ev.Y/scale
	root := v.root
	if v.dialog != nil {
		root = v.dialog
	}
	if ev.Kind == fego.PointerMove || ev.Kind == fego.PointerDown || ev.Kind == fego.PointerUp {
		v.pointerX, v.pointerY, v.pointerKnown = x, y, true
	}
	switch ev.Kind {
	case fego.PointerDown, fego.Scroll, fego.KeyDown:
		// Acting on the element replaces the hint until the pointer moves on.
		v.dismissTip()
	}
	if ev.Kind == fego.PointerDown && ev.Button == 1 {
		v.setFocusVisible(false)
	} else if ev.Kind == fego.KeyDown {
		v.setFocusVisible(true)
	}
	if v.popup != nil && v.popupInput(ev, x, y) {
		return
	}
	root = v.popoverRoot(root, ev, x, y)
	if v.dialog == nil {
		if action := v.toastButton(); action != nil && action.clip.contains(x, y) {
			root = action
		}
	}
	if v.dialogPlacement == bottomPanel && v.dialog != nil && v.dragDrawer(ev, x, y) {
		return
	}
	switch ev.Kind {
	case fego.PointerMove:
		if v.inputClick.field != nil && !v.inputClick.near(x, y) {
			v.inputClick = inputClick{}
		}
		if v.scrollDrag != nil {
			v.dragScroll(y)
			return
		}
		if v.popup == nil {
			v.trackTip(root, x, y)
		}
		e := hit(root, x, y)
		if e != v.hover {
			old := v.hover
			v.hover = e
			v.hoveredRow = -1
			if old != nil {
				if old.onHover != nil {
					old.onHover(-1, -1)
				} else {
					v.repaint(old, false)
				}
			}
			if e != nil && e.onHover == nil {
				v.repaint(e, false)
			}
		}
		v.setPointerCursor(elementCursor(e))
		if e != nil {
			if e.onHover != nil {
				e.onHover(x-e.rect.X, y-e.rect.Y)
			}
			if e.kind == kTable || e.style.tone == commandSurface || e.style.tone == suggestionSurface {
				next := -1
				bodyY := e.rect.Y + e.headerHeight()
				if y >= bodyY {
					i := int((y - bodyY + e.scroll) / e.rowHeight())
					if i < e.rowCount() {
						next = i
					}
				}
				v.updateHoveredRow(e, next)
			}
		}
		if e := v.pressed; e != nil {
			if e.has(flagSelectableText) && v.textSelect != nil {
				v.extendTextSelection(x, y)
			} else if e.kind == kSlider {
				v.slide(e, x)
			} else if e.kind == kInput || e.kind == kEditor {
				if cursor := v.textPosition(e, x, y); cursor != e.cursor {
					e.own().cursor = cursor
					v.invalidate(e, false)
				}
			}
		}
	case fego.PointerDown:
		v.stopFling()
		if ev.Button != 1 {
			return
		}
		if target := scrollHit(root, x, y); target != nil {
			track, thumb := scrollbar(target)
			if target.maxScroll() > 0 && track.contains(x, y) {
				v.scrollDrag = target
				v.scrollGrab = thumb.H / 2
				if thumb.contains(x, y) {
					v.scrollGrab = y - thumb.Y
				}
				v.dragScroll(y)
				return
			}
		}
		e := hit(root, x, y)
		v.pressed = e
		if e != nil && e.kind == kVirtualRow {
			e.parent.virtual.dragY = y
			v.focus(e.parent)
		} else {
			v.focus(e)
		}
		if e != nil {
			if e.has(flagSelectableText) {
				v.beginTextSelection(e, x, y, ev.Shift)
			}
			if e.kind == kEditor {
				state := e.sourceIndex()
				if ev.Alt {
					at := v.textPosition(e, x, y)
					state.extra = append(state.extra, Selection{at, at})
					v.pressed = nil
					v.invalidate(e, false)
					return
				}
				state.extra = state.extra[:0]
				if x >= e.rect.X+32 && x < v.inputInner(e).X {
					position := v.textPosition(e, v.inputInner(e).X+e.scrollX, y)
					line, _ := state.locate(e.text, position)
					if e.toggleGutter(line) {
						v.pressed = nil
						return
					}
				}
			}
			if e.kind == kInput || e.kind == kEditor {
				if e.kind == kInput {
					v.trackInputClick(e, x, y, ev.Shift)
				}
				e.own().cursor = v.textPosition(e, x, y)
				if !ev.Shift {
					e.own().anchor = e.cursor
				}
			}
			if e.kind == kSlider {
				if r := e.interval; r != nil {
					p := (x - e.rect.X - 8) / max(1, e.rect.W-16)
					r.activeHigh = p > (sliderFraction(e, r.value)+sliderFraction(e, r.high))/2
				}
				v.slide(e, x)
			}
			if e.rowCount() == 0 {
				v.invalidate(e, false)
			}
		}
	case fego.PointerCancel:
		v.scrollDrag = nil
		v.inputClick = inputClick{}
		if e := v.pressed; e != nil {
			v.pressed = nil
			if e.rowCount() == 0 {
				v.repaint(e, false)
			}
		}
	case fego.PointerUp:
		if ev.Button != 1 {
			return
		}
		if v.scrollDrag != nil {
			v.scrollDrag = nil
			return
		}
		e := v.pressed
		v.pressed = nil
		if v.inputClick.field != nil && v.inputClick.field == e {
			v.inputClick.released = v.inputClick.near(x, y)
		}
		if e != nil {
			if e.rowCount() == 0 {
				v.repaint(e, false)
			}
			if e.kind == kVirtualRow && e.parent != nil {
				l := e.parent.virtual
				if l.options.Reorder != nil && l.clip.contains(x, y) &&
					(y-l.dragY > 5 || l.dragY-y > 5) {
					pos := l.scroll + y - l.rect.Y
					before := l.index(pos)
					if before < l.options.Count && float64(pos) > (l.top(before)+l.top(before+1))/2 {
						before++
					}
					l.drop(int(e.rowIndex), before)
				} else if e == hit(root, x, y) {
					l.click(int(e.rowIndex), ev)
				}
				break
			}
			if e.has(flagSelectableText) && v.textSelect != nil {
				v.extendTextSelection(x, y)
				if v.textSelect.anchor != v.textSelect.caret {
					return
				}
			}
			if e == hit(root, x, y) {
				if click := v.inputClick; click.field == e && click.released && click.selectAll {
					e.own().anchor, e.cursor = 0, utf8.RuneCountInString(e.text)
					v.inputClick = inputClick{}
					v.invalidate(e, false)
				}
				v.activate(e, x, y)
			}
		}
	case fego.Scroll:
		if ev.ScrollPhase == 0 {
			v.stopFling()
		} else if ev.ScrollPhase == 2 {
			if v.fling.element != nil && time.Since(v.fling.sampleAt) < 120*time.Millisecond && math.Abs(float64(v.fling.velocity)) >= 60 {
				v.startFling()
			} else {
				v.stopFling()
			}
			return
		}
		e := scrollHit(root, x, y)
		for e != nil {
			if e.has(flagScrollable) || e.kind == kList || e.kind == kTable || e.kind == kTree || e.kind == kVirtualList || e.multiline {
				delta := ev.DY / scale
				if next := max(0, min(e.maxScroll(), e.scroll+delta)); next != e.scroll {
					v.scrollRows(e, next)
					if ev.ScrollPhase == 1 {
						v.sampleFling(e, delta)
					}
					break
				} else if ev.ScrollPhase == 1 {
					v.fling.velocity = 0
				}
			}
			e = e.parent
		}
	case fego.KeyDown:
		v.stopFling()
		if ev.Key == "Tab" {
			v.focusNext(ev.Shift)
			return
		}
		if ev.Key == "Escape" {
			if e := v.focused; e != nil && e.pagination == pageEntry {
				v.finishPageEdit(e)
			} else if v.popover.content != nil {
				trigger := v.popover.trigger
				v.closePopover()
				v.focus(trigger)
			} else if v.dialog != nil {
				v.doc.CloseDialog()
			} else {
				v.clearToasts()
			}
			return
		}
		e := v.focused
		if e == nil || !v.available(e) {
			return
		}
		if e.has(flagSelectableText) && v.textSelectionKey(e, ev) {
			return
		}
		if e.kind == kInput || e.kind == kEditor {
			if e.onNavigate != nil && (ev.Key == "ArrowUp" || ev.Key == "ArrowDown") {
				e.onNavigate(ev.Key)
			} else {
				v.editKey(e, ev)
			}
			return
		}
		if e.kind == kSlider && e.interval != nil && e.interval.key(ev) {
			return
		}
		if e.kind == kVirtualList || e.kind == kVirtualRow {
			if e.kind == kVirtualRow {
				e = e.parent
			}
			e.virtual.keyDown(ev)
			return
		}
		switch ev.Key {
		case "Enter", "Space":
			y := e.rect.Y + e.rect.H/2
			if e.rowCount() > 0 {
				if e.selected < 0 || e.selected >= e.rowCount() {
					return
				}
				y = e.rect.Y + e.headerHeight() + (float32(e.selected)+.5)*e.rowHeight() - e.scroll
			}
			v.activate(e, e.rect.X+e.rect.W/2, y)
		case "ArrowLeft", "ArrowRight", "ArrowUp", "ArrowDown", "Home", "End":
			v.navigate(e, ev.Key)
		}
	case fego.TextPreedit:
		e := v.focused
		if e != nil && !e.readOnly && !e.password && (e.kind == kInput || e.kind == kEditor) && len(ev.Text) <= 4096 {
			v.preedit, v.preeditCaret = ev.Text, ev.Start
			v.repaint(e, false)
		}
	case fego.Text, fego.TextEdit, fego.TextSelection:
		e := v.focused
		if e != nil && v.available(e) && (e.kind == kInput || e.kind == kEditor) && len(ev.Text) <= 4<<20 {
			if e.readOnly && ev.Kind != fego.TextSelection {
				return
			}
			if ev.Kind != fego.Text {
				n := utf8.RuneCountInString(e.text)
				e.own().anchor = min(n, max(0, ev.Start))
				e.own().cursor = min(n, max(0, ev.End))
				if ev.Kind == fego.TextSelection {
					v.invalidate(e, false)
					return
				}
			}
			s := ev.Text
			if !e.multiline {
				s = strings.ReplaceAll(strings.ReplaceAll(s, "\r", ""), "\n", "")
			}
			v.replaceSelection(e, s)
		}
	}
}

func (v *view) dragDrawer(ev fego.Event, x, y float32) bool {
	panel := v.dialog
	base := float32(v.size.Dy())/v.scale - panel.rect.H
	move := func(top float32) {
		if panel.rect.Y == top {
			return
		}
		v.invalidate(panel, false)
		v.moveLayout(panel, top, Rect{W: float32(v.size.Dx()) / v.scale, H: float32(v.size.Dy()) / v.scale})
		v.invalidate(panel, false)
	}
	if !v.drawerDragging {
		if ev.Kind == fego.PointerDown && ev.Button == 1 &&
			(Rect{panel.rect.X + (panel.rect.W-112)/2, panel.rect.Y, 112, 32}).contains(x, y) {
			v.drawerDragging = true
			v.drawerOrigin = y
			return true
		}
		return false
	}
	switch ev.Kind {
	case fego.PointerMove:
		move(base + max(0, y-v.drawerOrigin))
	case fego.PointerUp:
		v.drawerDragging = false
		if y-v.drawerOrigin >= 48 {
			v.doc.CloseDialog()
		} else {
			move(base)
		}
	case fego.PointerCancel:
		v.drawerDragging = false
		move(base)
	default:
		return false
	}
	return true
}

func (v *view) updateHoveredRow(e *Element, next int) {
	if next == v.hoveredRow {
		return
	}
	v.damage(e.rowPixels(v.hoveredRow, v.scale))
	v.damage(e.rowPixels(next, v.scale))
	v.hoveredRow = next
	v.scrolling = nil
	v.host.Invalidate()
}

func (e *Element) rowPixels(row int, scale float32) image.Rectangle {
	if row < 0 || row >= e.rowCount() {
		return image.Rectangle{}
	}
	// Match paintRows, which places rows in their anchor's frame.
	y0 := e.rect.Y + e.headerHeight()
	anchor, offset := e.rowFrame(e.scroll, scale)
	y := y0 + float32(row-anchor)*e.rowHeight()
	r := (Rect{e.rect.X, y, e.rect.W, e.rowHeight()}).pixels(scale).Sub(image.Pt(0, offset)).Intersect(e.clip.pixels(scale))
	r.Min.Y = max(r.Min.Y, int(math.Floor(float64(y0*scale))))
	return r
}

func scrollbar(e *Element) (track, thumb Rect) {
	if !e.has(flagScrollable) && e.kind != kVirtualList && e.kind != kEditor && e.inputWrap == nil && !(e.multiline && e.readOnly) && e.rowCount() == 0 {
		return
	}
	header := e.headerHeight()
	track = Rect{e.rect.X + e.rect.W - 9, e.rect.Y + header, 9, max(0, e.rect.H-header)}
	if e.virtual != nil && e.virtual.options.ScrollbarLeft {
		track.X = e.rect.X
	}
	if e.kind == kEditor || e.inputWrap != nil || e.multiline && e.readOnly {
		track.Y += 4
		track.H = max(0, track.H-8)
	}
	content := track.H + e.maxScroll()
	height := min(track.H, max(24, track.H*track.H/max(1, content)))
	y := track.Y + (track.H-height)*e.scroll/max(1, e.maxScroll())
	thumb = Rect{track.X, y, track.W, height}
	return
}
func (v *view) dragScroll(y float32) {
	e := v.scrollDrag
	track, thumb := scrollbar(e)
	fraction := max(0, min(1, (y-track.Y-v.scrollGrab)/max(1, track.H-thumb.H)))
	v.scrollRows(e, fraction*e.maxScroll())
}
func (v *view) focus(e *Element) {
	if e != nil && !v.available(e) {
		e = nil
	}
	if p := v.popover; p.content != nil && e != nil && !within(e, p.content) && !within(e, p.owner) {
		v.closePopover()
	}
	if v.focused == e {
		return
	}
	old := v.focused
	v.textSelect = nil
	v.inputClick = inputClick{}
	v.preedit = ""
	v.focused = e
	if old != nil {
		if old.kind == kInput && old.floatingLabel != "" && old.text == "" && old.placeholder != "" {
			v.damageFloatingTitle(old)
		}
		if old.pagination == pageEntry {
			old.closePageEntry()
		}
		v.invalidate(old, false)
	}
	if e != nil {
		if e.text == "" && v.showsFieldHint(e) {
			v.damageFloatingTitle(e)
		}
		v.invalidate(e, false)
		// Clicking text in the middle of a long message must not scroll it away.
		for parent := e.parent; parent != nil && (!e.has(flagSelectableText) || v.focusVisible); parent = parent.parent {
			if !parent.has(flagScrollable) {
				continue
			}
			top := parent.rect.Y + parent.style.padding[0]
			bottom := parent.rect.Y + parent.rect.H - parent.style.padding[2]
			previous := parent.scroll
			if e.rect.Y < top {
				parent.scroll = max(0, parent.scroll+e.rect.Y-top)
			} else if e.rect.Y+e.rect.H > bottom {
				parent.scroll = min(parent.maxScroll(), parent.scroll+e.rect.Y+e.rect.H-bottom)
			}
			if parent.scroll != previous {
				v.invalidate(parent, true)
			}
		}
	}
	v.updateCaret()
}

func (v *view) setFocusVisible(visible bool) {
	if v.focusVisible != visible {
		v.focusVisible = visible
		if v.focused != nil {
			v.repaint(v.focused, false)
		}
	}
}

func (v *view) available(e *Element) bool {
	if v.doc.live != v || e == nil {
		return false
	}
	var root *Element
	for p := e; p != nil; p = p.parent {
		if p.has(flagHidden) || p.has(flagDisabled) || p.view != v {
			return false
		}
		root = p
	}
	if root == v.popover.content {
		return v.available(v.popover.owner)
	}
	if root == v.toastButton() {
		return v.dialog == nil
	}
	if v.dialog != nil {
		return root == v.dialog
	}
	return root == v.root
}
func (v *view) focusNext(back bool) {
	var list []*Element
	var walk func(*Element)
	walk = func(e *Element) {
		if e.has(flagHidden) || e.has(flagDisabled) || (e.kind == kVirtualRow && (e.clip.W <= 0 || e.clip.H <= 0)) {
			return
		}
		if e.interactive() {
			list = append(list, e)
		}
		for _, c := range e.children {
			walk(c)
		}
		if e == v.popover.owner {
			walk(v.popover.content)
		}
	}
	r := v.root
	if v.dialog != nil {
		r = v.dialog
	}
	walk(r)
	if action := v.toastButton(); action != nil && v.dialog == nil {
		walk(action)
	}
	if len(list) == 0 {
		return
	}
	i := -1
	for j, e := range list {
		if e == v.focused {
			i = j
			break
		}
	}
	if back {
		if i < 0 {
			i = 0
		}
		i = (i - 1 + len(list)) % len(list)
	} else {
		i = (i + 1) % len(list)
	}
	v.focus(list[i])
}
func (v *view) activate(e *Element, x, y float32) {
	if e.onPoint != nil {
		e.onPoint(x-e.rect.X, y-e.rect.Y)
	}
	switch e.kind {
	case kCheck, kSwitch, kRadio:
		if e.kind == kRadio {
			e.SetChecked(true)
		} else {
			e.SetChecked(!e.checked)
		}
		if e.onToggle != nil {
			e.onToggle(e.checked)
		}
	case kSelect:
		v.openPopup(e, nil)
	case kList, kTree, kTable:
		if e.kind == kTable && y < e.rect.Y+e.headerHeight() {
			v.sortTable(e, x)
			break
		}
		i := int((y - e.rect.Y - e.headerHeight() + e.scroll) / e.rowHeight())
		if i < 0 || i >= e.rowCount() {
			break
		}
		e.SetSelected(i)
		if e.kind == kTree {
			n := e.visibleTree[i].node
			if len(n.Children) > 0 {
				e.own().expanded[n] = !e.expanded[n]
				e.rebuildTree()
				e.scroll = min(e.scroll, e.maxScroll())
				e.touch(false)
			}
		}
		if e.onSelect != nil {
			index := i
			if e.kind == kTable && len(e.order) > 0 {
				index = e.order[i]
			}
			e.onSelect(index)
		}
	case kRichText:
		if rw := e.richWrap; rw != nil {
			dx, dy := x-e.rect.X, y-e.rect.Y
			for _, run := range rw.runs[rw.firstAt(dy):] {
				if run.rect.Y > dy {
					break
				}
				if run.rect.contains(dx, dy) {
					if link := e.spans[run.span].Link; link != "" && e.onLink != nil {
						e.onLink(link)
					}
					break
				}
			}
			break
		}
		left := e.rect.X
		for _, sp := range e.spans {
			w, _ := v.text.Measure(sp.Text, v.font(e), sp.Bold || e.style.has(styleBold))
			if x >= left && x < left+w && sp.Link != "" && e.onLink != nil {
				e.onLink(sp.Link)
				break
			}
			left += w
		}
	}
	if e.onClick != nil {
		e.onClick()
	}
}
func (v *view) navigate(e *Element, key string) {
	if e.onNavigate != nil {
		e.onNavigate(key)
		return
	}
	if e.kind == kSlider {
		step := e.maximum/100 - e.minimum/100
		value := e.value
		switch key {
		case "ArrowLeft", "ArrowDown":
			value -= step
		case "ArrowRight", "ArrowUp":
			value += step
		case "Home":
			value = e.minimum
		case "End":
			value = e.maximum
		}
		e.SetValue(max(e.minimum, min(e.maximum, value)))
		if e.onValue != nil {
			e.onValue(e.value)
		}
		return
	}
	if e.kind == kSelect {
		i := e.selected
		if key == "ArrowDown" || key == "ArrowRight" {
			i++
		} else if key == "ArrowUp" || key == "ArrowLeft" {
			i--
		} else if key == "Home" {
			i = 0
		} else {
			i = len(e.options) - 1
		}
		if len(e.options) > 0 {
			e.SetSelected(max(0, min(len(e.options)-1, i)))
			if e.onSelect != nil {
				e.onSelect(e.selected)
			}
		}
		return
	}
	if n := e.rowCount(); n > 0 {
		i := e.selected
		switch key {
		case "ArrowDown":
			i++
		case "ArrowUp":
			i--
		case "Home":
			i = 0
		case "End":
			i = n - 1
		case "ArrowRight", "ArrowLeft":
			if e.kind == kTree && i >= 0 && i < n {
				e.own().expanded[e.visibleTree[i].node] = key == "ArrowRight"
				e.rebuildTree()
				e.touch(false)
			}
			return
		}
		i = max(0, min(n-1, i))
		e.revealRow(i)
		e.SetSelected(i)
		if e.onSelect != nil {
			index := i
			if e.kind == kTable && len(e.order) > 0 {
				index = e.order[i]
			}
			e.onSelect(index)
		}
	}
}
func (e *Element) revealRow(i int) {
	top := float32(i) * e.rowHeight()
	bottom := top + e.rowHeight()
	height := e.rect.H - e.headerHeight()
	next := e.scroll
	if top < next {
		next = top
	} else if bottom > next+height {
		next = bottom - height
	}
	next = max(0, min(next, e.maxScroll()))
	if e.view != nil {
		e.view.scrollRows(e, next)
	} else {
		e.scroll = next
	}
}

func (v *view) slide(e *Element, x float32) {
	f := max(0, min(1, (x-e.rect.X-8)/max(1, e.rect.W-16)))
	old := e.value
	value := e.minimum*(1-float64(f)) + e.maximum*float64(f)
	if r := e.interval; r != nil {
		r.move(value, r.activeHigh)
		return
	}
	e.SetValue(value)
	if old != e.value && e.onValue != nil {
		e.onValue(e.value)
	}
}
func (v *view) sortTable(e *Element, x float32) {
	col := 0
	left := e.rect.X
	flex := flexibleColumnWidth(e)
	for i, column := range e.columns {
		width := column.Width
		if width <= 0 {
			width = flex
		}
		if x < left+width {
			col = i
			break
		}
		left += width
	}
	if len(e.order) != len(e.rows) {
		e.own().order = make([]int, len(e.rows))
		for i := range e.order {
			e.own().order[i] = i
		}
	}
	value := func(i int) string {
		if col < len(e.rows[i]) {
			return e.rows[i][col]
		}
		return ""
	}
	ascending := true
	if len(e.order) > 1 {
		ascending = value(e.order[0]) > value(e.order[len(e.order)-1])
	}
	slices.SortStableFunc(e.order, func(i, j int) int {
		a, b := value(i), value(j)
		if !ascending {
			a, b = b, a
		}
		return strings.Compare(a, b)
	})
	e.own().selected = -1
	e.touch(false)
}
func (v *view) inputLineHeight(font float32) float32 {
	return v.text.LineHeight(font*v.scale, false) / v.scale
}

func (v *view) inputAdvance(text string, font float32) float32 {
	// Hinted glyph advances depend on the device-pixel font size.
	w, _ := v.text.Measure(text, font*v.scale, false)
	return w / v.scale
}

const bulletMask = "••••••••••••••••••••••••••••••••••••••••••••••••••••••••••••••••"

func passwordBullets(n int) string {
	if n <= 0 {
		return ""
	}
	if n <= 64 {
		return bulletMask[:n*3]
	}
	return strings.Repeat("•", n)
}

func inputDisplayLine(text string, password bool) string {
	if password {
		return passwordBullets(utf8.RuneCountInString(text))
	}
	return text
}

func (v *view) inputInner(e *Element) Rect {
	r := e.rect
	if e.floatingLabel != "" && e.captionControl() != nil {
		r = floatingFrame(r)
	}
	inner := Rect{r.X + 12, r.Y + 10, r.W - 24, r.H - 20}
	if e.pagination == pageEntry {
		inner.X, inner.W = r.X+7, max(0, r.W-14)
	}
	if !e.multiline {
		line := v.inputLineHeight(v.font(e))
		inner.Y = r.Y + (r.H-line)/2
		inner.H = line
	}
	if e.kind == kEditor {
		inner.X += 40
		inner.W -= 40
	}
	if e.inputWrap != nil {
		inner.W = max(1, inner.W-3)
	}
	return inner
}
func (v *view) textPosition(e *Element, x, y float32) int {
	if e.otpLength > 0 {
		return min(len(e.text), max(0, int((x-e.rect.X)/max(1, e.otpSlot(0).W))))
	}
	inner := v.inputInner(e)
	font := v.font(e)
	row := max(0, int((y-inner.Y+e.scroll)/v.inputLineHeight(font)))
	if e.inputWrap != nil {
		lines := v.inputVisualLines(e, inner.W, font)
		if row >= len(lines) {
			return utf8.RuneCountInString(e.text)
		}
		line := lines[row]
		return line.rune + v.text.Hit(e.text[line.start:line.end], font*v.scale, e.style.has(styleBold), (x-inner.X)*v.scale)
	}
	hitX := (x - inner.X + e.scrollX) * v.scale
	if e.kind == kEditor || (e.kind == kInput && e.multiline && e.inputWrap == nil) {
		s := e.sourceIndex()
		limit := s.count
		if e.kind == kEditor {
			limit = s.visibleCount()
		}
		if row >= limit {
			return s.runes
		}
		line := row
		if e.kind == kEditor {
			line = s.source(row)
		}
		head := s.head(e.text, line)
		seg := e.text[head.pos:lineEnd(e.text, head.pos)]
		if e.kind == kInput {
			seg = inputDisplayLine(seg, e.password)
		}
		return head.rune + v.text.Hit(seg, font*v.scale, false, hitX)
	}
	return v.text.Hit(inputDisplayLine(e.text, e.password), font*v.scale, false, hitX)
}

func runeByteOffset(s string, n int) int {
	for at := range s {
		if n <= 0 {
			return at
		}
		n--
	}
	return len(s)
}

func cursorByteOffset(s string, index *editorState, offset int) int {
	if index != nil {
		return index.byteAt(s, offset)
	}
	return runeByteOffset(s, offset)
}

func (v *view) caretPosition(e *Element, inner Rect) (float32, float32) {
	if e.otpLength > 0 {
		slot := e.otpSlot(min(e.cursor, e.otpLength-1))
		return slot.X + slot.W/2, inner.Y
	}
	font := v.font(e)
	lineH := v.inputLineHeight(font)
	if e.kind == kEditor || (e.kind == kInput && e.multiline && e.inputWrap == nil) {
		s := e.sourceIndex()
		i, line := s.locate(e.text, e.cursor)
		part := e.text[line.pos : line.pos+runeByteOffset(e.text[line.pos:], e.cursor-line.rune)]
		if e.kind == kInput {
			part = inputDisplayLine(part, e.password)
		} else {
			i = s.visual(i)
		}
		return inner.X + v.inputAdvance(part, font) - e.scrollX, inner.Y + float32(i)*lineH - e.scroll
	}
	if e.inputWrap != nil {
		lines := v.inputVisualLines(e, inner.W, font)
		row := inputVisualRow(lines, e.cursor)
		line := lines[row]
		part := e.text[line.start:line.end]
		x := v.wrappedAdvance(e, part[:runeByteOffset(part, e.cursor-line.rune)], font)
		return inner.X + x, inner.Y + float32(row)*lineH - e.scroll
	}
	prefix := e.text[:runeByteOffset(e.text, e.cursor)]
	return inner.X + v.inputAdvance(inputDisplayLine(prefix, e.password), font) - e.scrollX, inner.Y - e.scroll
}

func (v *view) inputCaretRect(e *Element, x, y float32) Rect {
	if e.otpLength > 0 {
		slot := e.otpSlot(min(e.cursor, e.otpLength-1))
		return Rect{x, slot.Y + (slot.H-14)/2, 1, 14}
	}
	font := v.font(e)
	lineH := v.inputLineHeight(font)
	if e.kind == kEditor {
		return Rect{x, y, 1.4, lineH}
	}
	height := min(lineH, font*1.25)
	return Rect{x, y + (lineH-height)/2, 1.4, height}
}

func (v *view) updateCaret() {
	e := v.focused
	if e == nil || (e.kind != kInput && e.kind != kEditor) {
		v.host.TextInput(false, image.Rectangle{})
		return
	}
	inner := v.inputInner(e)
	x, y := v.caretPosition(e, inner)
	previous := e.scrollX
	if e.inputWrap != nil {
		e.own().scrollX = 0
	} else if x > inner.X+inner.W-2 {
		e.own().scrollX += x - (inner.X + inner.W - 2)
	} else if x < inner.X {
		e.own().scrollX = max(0, e.scrollX-(inner.X-x))
	}
	if e.scrollX != previous {
		x, y = v.caretPosition(e, inner)
	}
	r := v.inputCaretRect(e, x, y)
	if e.readOnly {
		v.host.TextInput(false, image.Rectangle{})
		return
	}
	v.host.TextInput(true, r.pixels(v.scale))
	if h, ok := v.host.(interface {
		SetTextInputState(string, int, int, bool, bool)
	}); ok {
		h.SetTextInputState(e.text, e.anchor, e.cursor, e.password, e.otpLength > 0 || e.pagination == pageEntry)
	}
}

type textUndo struct {
	removed         string
	start, inserted int
}

func (e *Element) remember(start, end, inserted int) {
	const maxUndoBytes = 4 << 20
	state := e.own()
	if end-start > maxUndoBytes {
		state.undo, state.undoBytes = nil, 0
		return
	}
	removed := e.text[start:end]
	if start != 0 || end != len(e.text) {
		// A substring must not keep the old document's backing string alive.
		removed = strings.Clone(removed)
	}
	state.undoBytes += len(removed)
	state.undo = append(state.undo, textUndo{removed, start, inserted})
	for len(state.undo) > 64 || state.undoBytes > maxUndoBytes {
		state.undoBytes -= len(state.undo[0].removed)
		state.undo[0] = textUndo{}
		state.undo = state.undo[1:]
	}
}

func (v *view) replaceSelection(e *Element, text string) {
	if e.readOnly || len(text) > 4<<20 || v.editCarets(e, text, "") || (text == "" && e.cursor == e.anchor) {
		return
	}
	a, b := min(e.cursor, e.anchor), max(e.cursor, e.anchor)
	if e.pagination == pageEntry {
		if len(e.text)-(b-a)+len(text) > e.count {
			return
		}
		for i := range len(text) {
			if text[i] < '0' || text[i] > '9' {
				return
			}
		}
	}
	// Text input is bounded at its external clipboard/IME boundary.
	length := 0
	var state *editorState
	if e.kind == kEditor || (e.kind == kInput && e.multiline && e.inputWrap == nil) {
		state = e.sourceIndex()
		length = state.runes
	} else {
		length = utf8.RuneCountInString(e.text)
	}
	newRunes := utf8.RuneCountInString(text)
	if length-(b-a)+newRunes > 1<<20 {
		return
	}
	if e.otpLength > 0 {
		original := text
		text = otpDigits(text, e.otpLength-(len(e.text)-(b-a)))
		if text == "" && original != "" {
			return
		}
	}
	var start, end int
	if state != nil {
		start, end = state.byteAt(e.text, a), state.byteAt(e.text, b)
	} else {
		start, end = runeByteOffset(e.text, a), runeByteOffset(e.text, b)
	}
	sameRow := e.kind == kInput && e.multiline && e.inputWrap == nil &&
		!strings.ContainsRune(e.text[start:end], '\n') && !strings.ContainsRune(text, '\n')
	e.remember(start, end, len(text))
	if state != nil {
		state.splice(e.text, a, b, start, end, text, newRunes)
	}
	previousText := e.text
	e.text = e.text[:start] + text + e.text[end:]
	e.own().cursor = a + utf8.RuneCountInString(text)
	e.own().anchor = e.cursor
	v.edited(e, previousText, sameRow)
}
func (v *view) edited(e *Element, previousText string, sameRow bool) {
	oldScroll, oldScrollX := e.scroll, e.scrollX
	e.scroll = min(e.scroll, e.maxScroll())
	v.revealInputCaret(e)
	v.updateCaret()
	if sameRow && v.focused == e && !e.readOnly && e.kind == kInput && e.multiline && e.inputWrap == nil &&
		!v.needsLayout && !v.size.Empty() && oldScroll == e.scroll && oldScrollX == e.scrollX &&
		(previousText == "") == (e.text == "") && e.cursor == e.anchor {
		inner := v.inputInner(e)
		_, y := v.caretPosition(e, inner)
		lineH := v.inputLineHeight(v.font(e))
		v.accessDirty = true
		v.scrolling = nil
		v.damage(Rect{inner.X, y, inner.W, lineH}.intersect(e.clip).pixels(v.scale).Inset(-2))
		v.host.Invalidate()
	} else {
		e.touchInputText(previousText, false)
	}
	if e.onChange != nil {
		e.onChange(e.text)
	}
}
func (v *view) revealInputCaret(e *Element) {
	if e.multiline {
		inner := v.inputInner(e)
		_, y := v.caretPosition(e, inner)
		lineH := v.inputLineHeight(v.font(e))
		if y < inner.Y {
			e.scroll = max(0, e.scroll-(inner.Y-y))
		} else if y+lineH > inner.Y+inner.H {
			e.scroll = min(e.maxScroll(), e.scroll+y+lineH-inner.Y-inner.H)
		}
	}
}

func (v *view) editKey(e *Element, ev fego.Event) {
	if e.readOnly {
		if ev.Control || ev.Super {
			switch ev.Key {
			case "x", "X", "v", "V", "z", "Z":
				return
			}
		}
		switch ev.Key {
		case "Backspace", "Delete", "Enter":
			return
		}
	}
	if e.kind == kEditor && v.sourceKey(e, ev) {
		return
	}
	command := ev.Control || ev.Super
	var index *editorState
	length := 0
	if e.kind == kEditor || (e.kind == kInput && e.multiline && e.inputWrap == nil) {
		index = e.sourceIndex()
		length = index.runes
	} else {
		length = utf8.RuneCountInString(e.text)
	}
	if command {
		switch ev.Key {
		case "a", "A":
			e.own().anchor = 0
			e.own().cursor = length
			e.touch(false)
			return
		case "c", "C", "x", "X":
			if e.password {
				return
			}
			a, b := min(e.cursor, e.anchor), max(e.cursor, e.anchor)
			startB, endB := cursorByteOffset(e.text, index, a), cursorByteOffset(e.text, index, b)
			v.host.SetClipboard(e.text[startB:endB])
			if ev.Key == "x" || ev.Key == "X" {
				v.replaceSelection(e, "")
			}
			return
		case "v", "V":
			s := v.host.Clipboard()
			if s == "" || len(s) > 4<<20 || v.focused != e || !v.available(e) {
				return
			}
			if !e.multiline {
				s = strings.ReplaceAll(strings.ReplaceAll(s, "\r", ""), "\n", "")
			}
			v.replaceSelection(e, s)
			return
		case "z", "Z":
			if len(e.undo) > 0 {
				last := e.undo[len(e.undo)-1]
				previousText := e.text
				e.text = e.text[:last.start] + last.removed + e.text[last.start+last.inserted:]
				e.markEditorEdit()
				if e.editor != nil {
					e.editor.extra, e.editor.folds = nil, nil
				}
				e.own().undoBytes -= len(last.removed)
				e.undo[len(e.undo)-1] = textUndo{}
				e.own().undo = e.undo[:len(e.undo)-1]
				e.own().cursor = utf8.RuneCountInString(e.text)
				e.own().anchor = e.cursor
				v.edited(e, previousText, false)
			}
			return
		}
	}
	old := e.cursor
	switch ev.Key {
	case "Backspace":
		if e.cursor == e.anchor && e.cursor > 0 {
			e.own().anchor = e.cursor - 1
		}
		v.replaceSelection(e, "")
		return
	case "Delete":
		if e.cursor == e.anchor && e.cursor < length {
			e.own().anchor = e.cursor + 1
		}
		v.replaceSelection(e, "")
		return
	case "Enter":
		if e.multiline {
			v.replaceSelection(e, "\n")
		} else if e.submit != nil {
			e.submit()
		} else if e.onClick != nil {
			e.onClick()
		}
		return
	case "ArrowLeft":
		e.own().cursor = max(0, e.cursor-1)
		if command && e.cursor > 0 {
			pos := cursorByteOffset(e.text, index, e.cursor)
			if e.cursor < length {
				for e.cursor > 0 {
					r, _ := utf8.DecodeRuneInString(e.text[pos:])
					if !unicode.IsSpace(r) {
						break
					}
					_, size := utf8.DecodeLastRuneInString(e.text[:pos])
					pos -= size
					e.own().cursor--
				}
			}
			for e.cursor > 0 {
				r, size := utf8.DecodeLastRuneInString(e.text[:pos])
				if unicode.IsSpace(r) {
					break
				}
				pos -= size
				e.own().cursor--
			}
		}
	case "ArrowRight":
		e.own().cursor = min(length, e.cursor+1)
		if command && e.cursor < length {
			pos := cursorByteOffset(e.text, index, e.cursor)
			for e.cursor < length {
				r, size := utf8.DecodeRuneInString(e.text[pos:])
				if unicode.IsSpace(r) {
					break
				}
				pos += size
				e.own().cursor++
			}
		}
	case "Home":
		if command {
			e.own().cursor = 0
		} else if index != nil {
			_, line := index.locate(e.text, e.cursor)
			e.own().cursor = line.rune
		} else {
			pos := runeByteOffset(e.text, e.cursor)
			nl := strings.LastIndexByte(e.text[:pos], '\n') + 1
			e.own().cursor -= utf8.RuneCountInString(e.text[nl:pos])
		}
	case "End":
		if command {
			e.own().cursor = length
		} else if index != nil {
			_, line := index.locate(e.text, e.cursor)
			e.own().cursor = line.rune + utf8.RuneCountInString(e.text[line.pos:lineEnd(e.text, line.pos)])
		} else {
			pos := runeByteOffset(e.text, e.cursor)
			le := lineEnd(e.text, pos)
			e.own().cursor += utf8.RuneCountInString(e.text[pos:le])
		}
	case "ArrowUp", "ArrowDown":
		x, y := v.caretPosition(e, v.inputInner(e))
		dy := v.inputLineHeight(v.font(e))
		if ev.Key == "ArrowUp" {
			dy = -dy
		}
		e.own().cursor = v.textPosition(e, x, y+dy+v.font(e)*.3)
	default:
		return
	}
	if !ev.Shift {
		e.own().anchor = e.cursor
	}
	if old != e.cursor {
		if index != nil {
			v.revealEditorCaret(e)
		} else {
			if e.inputWrap != nil {
				v.revealInputCaret(e)
			}
			e.touch(false)
		}
		v.updateCaret()
	}
}
