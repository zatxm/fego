package ui

import (
	"image"
	"image/color"
	"math"
	"runtime"
	"sync"
	"time"

	"github.com/zatxm/fego/v26"
	fonttext "github.com/zatxm/fego/v26/internal/text"
	"golang.org/x/image/font/sfnt"
)

type Document struct {
	onDialogDismiss func()
	root            *Element
	theme           Theme
	live            *view
	monoRegular     *sfnt.Font
	monoBold        *sfnt.Font
}

func View(root *Element) *Document {
	if root == nil || root.parent != nil || root.view != nil {
		panic("ui: View needs a root element")
	}
	return (&Document{root: root}).Theme(Light)
}
func (d *Document) Theme(theme Theme) *Document {
	if theme.InputBorder == (Color{}) {
		theme.InputBorder = theme.Border
	}
	if theme.Ring == (Color{}) {
		theme.Ring = theme.Accent
	}
	if theme.Sidebar == (Color{}) {
		theme.Sidebar = theme.Surface
	}
	if theme.Chart == ([5]Color{}) {
		theme.Chart = Light.Chart
		theme.Chart[0] = theme.Accent
	}

	d.theme = theme
	if d.live != nil {
		d.live.theme = theme
		d.live.decorate()
		d.live.invalidate(d.root, true)
	}
	return d
}

// MonospaceFont sets the faces used by Painter.UseMonospace. A nil bold face
// uses regular for both weights. A nil regular face restores built-in Go Mono.
func (d *Document) MonospaceFont(regular, bold *sfnt.Font) *Document {
	d.monoRegular, d.monoBold = regular, bold
	if v := d.live; v != nil {
		if v.mono != nil {
			v.mono.Close()
		}
		v.mono = d.newMonospace()
		v.repaint(d.root, false)
	}
	return d
}

func (d *Document) newMonospace() *fonttext.System {
	if d.monoRegular != nil {
		return fonttext.NewMonospaceWith(d.monoRegular, d.monoBold)
	}
	return nil
}

// Dispatcher returns the owning window's thread-safe Update function. Obtain
// it on the UI thread before starting a worker. It returns nil if unmounted
// or if a custom host does not implement Update.
func (d *Document) Dispatcher() func(func()) {
	if d.live != nil {
		if host, ok := d.live.host.(interface{ Update(func()) }); ok {
			return host.Update
		}
	}
	return nil
}

func (d *Document) Mount(host fego.Host) fego.View {
	if d.live != nil || d.root.view != nil || d.root.parent != nil {
		panic("ui: a Document belongs to one window")
	}
	v := &view{doc: d, root: d.root, host: host, theme: d.theme, text: fonttext.New(), needsLayout: true, focusVisible: true, hoveredRow: -1}
	v.mono = d.newMonospace()
	v.directPaint = v.paintRegion
	v.decorate()
	if r, ok := host.(regionHost); ok && r.RetainsPixels() {
		v.region = r
	}
	d.live = v
	d.root.attach(v)
	return v
}

func (v *view) decorate() {
	if h, ok := v.host.(interface {
		SetDecorationColors(color.RGBA, color.RGBA, color.RGBA, color.RGBA, color.RGBA)
	}); ok {
		t := v.theme
		h.SetDecorationColors(t.Sidebar, t.Text, t.Muted, mix(t.Sidebar, t.Border, float32(t.Border.A)/255), t.Raised)
	}
}

// regionHost windows retain presented pixels and send Paint after losing them.
type regionHost interface {
	RetainsPixels() bool
	PresentRegion(*image.RGBA)
}

// Upper bound for a paint or raster band. Desktop uploads often have another
// copy in a native staging buffer, so keep those bands smaller.
const regionBandBytes = 384<<10 - 64

// A band above this size is kept only while frames keep needing it: a frame
// that paints only small regions or a pause without frames releases it.
const (
	smallBandBytes = 64 << 10
	bandIdle       = 250 * time.Millisecond
)

type view struct {
	doc                     *Document
	root                    *Element
	host                    fego.Host
	theme                   Theme
	text, mono              *fonttext.System
	img                     *image.RGBA // full surface, only for hosts without region
	region                  regionHost
	band                    image.RGBA
	bandMem                 []byte
	bandNeed                int
	bandOversized           bool
	bandMu                  sync.Mutex // the idle timer releases bandMem off the UI thread
	bandTimer               *time.Timer
	size                    image.Rectangle
	scale                   float32
	dirty                   []image.Rectangle
	needsLayout             bool
	dialogOnly              bool
	reflowed                bool
	hover, pressed, focused *Element
	textSelect              *textSelection
	inputClick              inputClick
	hoveredRow              int
	focusVisible            bool
	scrollDrag              *Element
	scrollGrab              float32
	pointerX, pointerY      float32
	pointerCursor           string
	pointerKnown            bool
	cursorDirty             bool
	popup                   *popup
	popupState              popup
	popover                 popover
	dialog                  *Element
	dialogShade             uint8
	dialogFade              func()
	dialogPlacement         panelPlacement
	dialogLines             map[*Element]string
	drawerDragging          bool
	drawerOrigin            float32
	returnFocus             *Element
	toasts                  [3]notification
	toastCount              int
	toastCancel             func()
	tip                     tooltip
	frames, paints          uint64
	preedit                 string
	preeditCaret            int
	accessDirty             bool
	access                  map[uint64]accessTarget
	accessNodes             []fego.AccessNode
	rowLabels               map[[2]uint64]string
	directPaint             func(*image.RGBA, image.Rectangle)
	canvas                  *Painter
	scrolling               *pixelScroll
	scrollState             pixelScroll
	scrollCheck             *Element
	scrollCopyOK            bool
	painter                 Painter
	rowSurface              image.RGBA
	fling                   flingState
	layoutGen               uint32
	inLayout                bool
}

func (v *view) beginMeasurePass() {
	v.layoutGen++
	if v.layoutGen == 0 {
		v.layoutGen = 1
	}
}

func (v *view) ResetPresenter() {
	v.region = nil
	if r, ok := v.host.(regionHost); ok && r.RetainsPixels() {
		v.region = r
	}
	v.size = image.Rectangle{}
}

func (v *view) Close() {
	v.stopFling()
	v.closePopover()
	v.clearToasts()
	v.dismissTip()
	if v.dialogFade != nil {
		v.dialogFade()
		v.dialogFade = nil
	}
	v.rowLabels = nil
	v.img = nil
	v.bandMu.Lock()
	if v.bandTimer != nil {
		v.bandTimer.Stop()
	}
	v.releaseBand()
	v.bandMu.Unlock()
	v.root.attach(nil)
	if v.dialog != nil {
		v.dialog.attach(nil)
		v.doc.dialogDismissed()
	}
	v.doc.live = nil
	v.access = nil
	v.accessNodes = nil
	v.dirty = nil
	v.dialogLines = nil
	v.textSelect = nil
	v.canvas = nil
	v.popup, v.popupState = nil, popup{}
	v.popover = popover{}
	v.tip = tooltip{}
	v.rowSurface = image.RGBA{}
	v.text.Close()
	if v.mono != nil {
		v.mono.Close()
	}
}
func (v *view) invalidate(e *Element, layout bool) {
	v.accessDirty = true
	v.repaint(e, layout)
}

func (v *view) repaint(e *Element, layout bool) {
	v.scrolling = nil
	if layout {
		if c := v.popover.content; c != nil && within(e, c) {
			v.popover.layout = true
			v.host.Invalidate()
			return
		}
		v.scrollCheck = nil
		// A pending window layout always takes precedence over a dialog edit.
		v.dialogOnly = (!v.needsLayout || v.dialogOnly) && v.dialog != nil && within(e, v.dialog)
		v.needsLayout = true
	} else if !v.size.Empty() {
		if e.parent != nil && e.parent.style.tone == groupSurface {
			e = e.parent
		}
		v.damage(e.rect.pixels(v.scale).Inset(-e.paintPadding(v.scale)))
	}
	v.host.Invalidate()
}
func (v *view) damage(r image.Rectangle) {
	r = r.Intersect(v.size)
	if r.Empty() {
		return
	}
	for i, d := range v.dirty {
		if d.Inset(-1).Overlaps(r) {
			v.dirty[i] = d.Union(r)
			return
		}
	}
	if len(v.dirty) >= 8 {
		for _, d := range v.dirty {
			r = r.Union(d)
		}
		v.dirty = v.dirty[:0]
	}
	v.dirty = append(v.dirty, r)
}
func (v *view) frame(force bool) {
	w, h, scale := v.host.Size()
	if w < 1 || h < 1 {
		return
	}
	if w > 16384 || h > 16384 || int64(w)*int64(h) > 64<<20 {
		panic("ui: window exceeds pixel budget")
	}
	if scale <= 0 || math.IsNaN(float64(scale)) || math.IsInf(float64(scale), 0) {
		scale = 1
	}
	if v.size.Dx() != w || v.size.Dy() != h || v.scale != scale {
		v.size = image.Rect(0, 0, w, h)
		v.img = nil
		if v.region == nil {
			v.img = image.NewRGBA(v.size)
		}
		v.scale = scale
		v.dialogOnly = false
		v.needsLayout = true
	}
	if v.needsLayout {
		v.inLayout = true
		v.beginMeasurePass()
		v.accessDirty = true
		v.scrolling = nil
		r := Rect{W: float32(w) / scale, H: float32(h) / scale}
		v.reflowed = false
		local := v.dialogOnly && v.dialog != nil && v.popup == nil && !v.tip.shown && !force
		v.dialogOnly = false
		if local {
			v.damage(v.dialog.rect.pixels(scale).Inset(-v.dialog.paintPadding(scale)))
		} else {
			v.layout(v.root, r, r)
			if v.reflowed {
				v.beginMeasurePass()
				v.layout(v.root, r, r)
			}
		}
		if v.dialog != nil {
			dw, dh := v.measure(v.dialog)
			dw = min(dw, max(0, r.W-32))
			dh = min(dh, max(0, r.H-32))
			bounds := Rect{(r.W - dw) / 2, (r.H - dh) / 2, dw, dh}
			switch v.dialogPlacement {
			case rightPanel:
				dw = min(dw, r.W*.75)
				bounds = Rect{r.W - dw, 0, dw, r.H}
			case bottomPanel:
				dh = min(dh, r.H*.8)
				bounds = Rect{0, r.H - dh, r.W, dh}
			}
			if v.dialog.style.tone == dialogSurface && v.dialogPlacement == centerPanel {
				bounds = v.fitDialog(bounds, r)
			}
			v.layout(v.dialog, bounds, r)
		}
		v.layoutPopover()
		v.layoutToastButton()
		if v.popup != nil {
			v.placePopup(v.popup)
		}
		if v.textSelect != nil {
			v.layoutTextSelection()
		}
		v.inLayout = false
		if local {
			v.damage(v.dialog.rect.pixels(scale).Inset(-v.dialog.paintPadding(scale)))
		} else {
			v.dirty = append(v.dirty[:0], v.size)
		}
		v.needsLayout = false
		v.cursorDirty = true
	} else if v.popover.layout {
		v.inLayout = true
		v.beginMeasurePass()
		v.layoutPopover()
		v.inLayout = false
		v.cursorDirty = true
	}
	if v.cursorDirty {
		v.cursorDirty = false
		v.refreshPointerCursor()
	}
	if force && v.region != nil {
		// A retained window asks to paint only after it lost pixels.
		v.scrolling = nil
		v.dirty = append(v.dirty[:0], v.size)
	}
	if v.accessDirty {
		v.updateCaret()
	}
	if len(v.dirty) == 0 {
		v.flushAccessibility()
		if force {
			v.host.Present(v.img, []image.Rectangle{v.img.Rect})
		}
		return
	}
	if host, ok := v.host.(interface{ PresentationReady() bool }); ok && !host.PresentationReady() {
		v.flushAccessibility()
		return
	}
	v.frames++
	scroll := v.scrolling
	v.scrolling = nil
	if scroll != nil {
		dst := scroll.rect.Intersect(scroll.rect.Add(image.Pt(0, scroll.dy)))
		if v.region == nil {
			movePixels(v.img, scroll.rect, scroll.dy)
		} else if !v.scrollPixels(scroll) {
			// Without a native copy the exposed strips cannot reuse retained pixels.
			dst = image.Rectangle{}
		}
		full := scroll.full
		v.dirty = v.dirty[:0]
		for _, r := range []image.Rectangle{
			image.Rect(full.Min.X, full.Min.Y, full.Max.X, dst.Min.Y),
			image.Rect(full.Min.X, dst.Max.Y, full.Max.X, full.Max.Y),
			image.Rect(full.Min.X, dst.Min.Y, dst.Min.X, dst.Max.Y),
			image.Rect(dst.Max.X, dst.Min.Y, full.Max.X, dst.Max.Y),
		} {
			if !r.Empty() {
				v.dirty = append(v.dirty, r)
			}
		}
		if dst.Empty() {
			v.dirty = append(v.dirty[:0], full)
		} else {
			v.damageCopiedOverlays(scroll, dst)
		}
	}
	if v.region != nil {
		if direct, ok := v.region.(interface {
			PresentDirect([]image.Rectangle, func(*image.RGBA, image.Rectangle)) bool
		}); ok &&
			direct.PresentDirect(v.dirty, v.directPaint) {
			// The compositor can read the pixels directly from the painted buffer.
		} else if batch, ok := v.region.(interface{ PresentRegions(func(func(*image.RGBA))) }); ok {
			batch.PresentRegions(v.paintBands)
		} else {
			v.paintBands(v.region.PresentRegion)
		}
	} else {
		for _, d := range v.dirty {
			v.paintRegion(v.img, d)
		}
		damage := v.dirty
		if scroll != nil && !v.scrollPixels(scroll) {
			damage = v.dirty[:1]
			damage[0] = scroll.full
		}
		v.host.Present(v.img, damage)
	}
	v.paints += uint64(len(v.dirty))
	if cap(v.dirty) > 16 {
		v.dirty = nil
	} else {
		v.dirty = v.dirty[:0]
	}
	v.flushAccessibility()
}

func (v *view) flushAccessibility() {
	if !v.accessDirty {
		return
	}
	if mon, ok := v.host.(interface{ AccessibilityActive() bool }); ok && !mon.AccessibilityActive() {
		return
	}
	v.accessDirty = false
	v.updateAccessibility()
}

func (v *view) RefreshAccessibility() {
	v.accessDirty = false
	v.updateAccessibility()
}

func paintBandRows(d image.Rectangle) int {
	// A small update (for example two selected rows) still fits a single
	// upload. Limit scratch storage when the repaint needs multiple bands.
	if d.Dy() <= regionBandBytes/(4*d.Dx()) {
		return d.Dy()
	}
	limit := 192<<10 - 64
	switch runtime.GOOS {
	case "linux":
		// Keep X11 staging within the 128 KiB idle upload budget.
		limit = 128<<10 - 64
	case "android":
		// Keep whole rows of Android tiles together. Otherwise a theme
		// change can turn a flat background into hundreds of bitmaps.
		const tileRows = 64
		limit = regionBandBytes
		if d.Min.Y%tileRows == 0 && d.Dy() >= tileRows && 4*d.Dx()*tileRows <= limit {
			return tileRows
		}
	}
	rows := max(1, limit/(4*d.Dx()))
	// Balance the last band without adding an extra paint traversal.
	count := (d.Dy() + rows - 1) / rows
	return (d.Dy() + count - 1) / count
}

func (v *view) paintBands(upload func(*image.RGBA)) {
	v.bandMu.Lock()
	for _, d := range v.dirty {
		rows := paintBandRows(d)
		for y := d.Min.Y; y < d.Max.Y; y += rows {
			band := v.scratch(image.Rect(d.Min.X, y, d.Max.X, min(y+rows, d.Max.Y)))
			v.paintRegion(band, band.Rect)
			upload(band)
		}
	}
	if cap(v.bandMem) > smallBandBytes {
		// Two smaller frames distinguish sustained interaction from a single partial repaint.
		oversized := v.bandNeed <= cap(v.bandMem)*2/3
		if v.bandNeed <= smallBandBytes || (oversized && v.bandOversized) {
			v.releaseBand()
		} else if v.bandTimer == nil {
			v.bandTimer = time.AfterFunc(bandIdle, v.trimBand)
		} else {
			v.bandTimer.Reset(bandIdle)
		}
		v.bandOversized = oversized
	}
	v.bandNeed = 0
	v.bandMu.Unlock()
}

func (v *view) damageCopiedOverlays(scroll *pixelScroll, dst image.Rectangle) {
	e := scroll.element
	// Repaint highlights that moved with the copied pixels.
	rowDamage := func(i int) {
		if row := e.rowPixels(i, v.scale).Intersect(dst); !row.Empty() {
			v.dirty = append(v.dirty, row)
		}
	}
	if scroll.eraseRow >= 0 {
		rowDamage(scroll.eraseRow)
	}
	if scroll.selected != e.selected {
		rowDamage(scroll.selected)
		rowDamage(e.selected)
	}
	if scroll.copyThumb {
		old := e.rowScrollThumb(scroll.start).pixels(v.scale).Add(image.Pt(0, scroll.dy))
		next := e.rowScrollThumb(e.scroll).pixels(v.scale)
		if area := old.Union(next).Intersect(dst); !area.Empty() {
			v.dirty = append(v.dirty, area)
		}
	}
	if !scroll.oldCaret.Empty() {
		if r := scroll.oldCaret.Add(image.Pt(0, scroll.dy)).Intersect(dst); !r.Empty() {
			v.dirty = append(v.dirty, r)
		}
	}
	if !scroll.newCaret.Empty() {
		if r := scroll.newCaret.Intersect(dst); !r.Empty() {
			v.dirty = append(v.dirty, r)
		}
	}
}

func (v *view) scrollPixels(scroll *pixelScroll) bool {
	host, ok := v.host.(interface {
		ScrollPixels(image.Rectangle, image.Point) bool
	})
	return ok && host.ScrollPixels(scroll.rect, image.Pt(0, scroll.dy))
}

// scratch reuses one band-sized image whose bounds are window pixels.
func (v *view) scratch(r image.Rectangle) *image.RGBA {
	n := 4 * r.Dx() * r.Dy()
	v.bandNeed = max(v.bandNeed, n)
	if cap(v.bandMem) < n {
		v.releaseBand()
		v.bandMem = bandAlloc((n + 4095) &^ 4095)
	}
	v.band.Pix, v.band.Stride, v.band.Rect = v.bandMem[:n], 4*r.Dx(), r
	return &v.band
}

func (v *view) trimBand() {
	v.bandMu.Lock()
	if cap(v.bandMem) > smallBandBytes {
		v.releaseBand()
	}
	v.bandMu.Unlock()
}

// releaseBand runs with bandMu held.
func (v *view) releaseBand() {
	bandFree(v.bandMem)
	v.bandMem, v.band = nil, image.RGBA{}
	v.bandOversized = false
}

func (v *view) dialogOpaqueInterior() image.Rectangle {
	d := v.dialog
	if d == nil || d.has(flagHidden) || v.needsLayout {
		return image.Rectangle{}
	}
	s := &d.style
	var opaque bool
	if s.has(styleBgSet) {
		opaque = s.bg.A == 255
	} else {
		switch s.tone {
		case dialogSurface, sheetSurface, drawerSurface:
			opaque = v.theme.Background.A == 255
		case commandSurface:
			opaque = v.theme.Surface.A == 255
		default:
			opaque = s.has(styleCard) && v.theme.Surface.A == 255
		}
	}
	if !opaque {
		return image.Rectangle{}
	}
	inset := int(math.Ceil(float64((s.radius + 1) * v.scale)))
	inner := d.rect.pixels(v.scale).Inset(max(1, inset)).Intersect(v.size)
	if inner.Empty() {
		return image.Rectangle{}
	}
	return inner
}

func (v *view) paintRegion(dst *image.RGBA, d image.Rectangle) {
	scale := v.scale
	p := &v.painter
	*p = Painter{dst: dst, clip: d, scale: scale, text: v.text, mono: &v.mono, theme: v.theme}
	if !d.In(v.dialogOpaqueInterior()) {
		p.fillPixels(d, v.theme.Background)
		v.paint(p, v.root, false)
		if shade := v.theme.DialogBackdrop; shade.A == 0 {
			p.fillPixels(d, RGBA(0, 0, 0, v.dialogShade))
		} else if v.dialog != nil {
			p.fillPixels(d, shade)
		}
	}
	if v.dialog != nil {
		v.paint(p, v.dialog, false)
	}
	if v.popover.content != nil {
		v.paint(p, v.popover.content, false)
	}
	if v.popup != nil {
		v.paintPopup(p)
	}
	v.paintToasts(p)
	v.paintTip(p)
	*p = Painter{}
}

// Stats helps tests distinguish event-driven repainting from an idle frame loop.
type Stats struct{ Frames, PaintedRegions uint64 }

func (d *Document) Stats() Stats {
	if d.live == nil {
		return Stats{}
	}
	return Stats{d.live.frames, d.live.paints}
}

type panelPlacement uint8

const (
	centerPanel panelPlacement = iota
	rightPanel
	bottomPanel
)

func (d *Document) ShowDialog(content *Element) { d.showDialog(content, centerPanel) }

// ShowDialogWithDismiss calls dismissed once when the dialog is closed or replaced.
func (d *Document) ShowDialogWithDismiss(content *Element, dismissed func()) {
	if d.live == nil {
		if dismissed != nil {
			dismissed()
		}
		return
	}
	d.showDialog(content, centerPanel)
	d.onDialogDismiss = dismissed
}
func (d *Document) dialogDismissed() {
	fn := d.onDialogDismiss
	d.onDialogDismiss = nil
	if fn != nil {
		fn()
	}
}

func (d *Document) showDialog(content *Element, placement panelPlacement) {
	v := d.live
	if v == nil {
		return
	}
	if content.parent != nil || content.view != nil {
		panic("ui: dialog must be detached")
	}
	v.closePopover()
	v.closePopup()
	opening := v.dialog == nil
	if opening {
		v.returnFocus = v.focused
		v.forget(v.root)
	} else {
		v.forget(v.dialog)
		v.dialog.attach(nil)
		d.dialogDismissed()
	}
	v.dialogLines = nil
	v.dialog = content
	v.dialogPlacement = placement
	v.drawerDragging = false
	content.attach(v)
	v.focused = nil
	if opening {
		v.fadeDialogShade(128)
	}
	v.invalidate(v.root, true)
}
func (d *Document) CloseDialog() {
	v := d.live
	if v == nil || v.dialog == nil {
		return
	}
	v.forget(v.dialog)
	v.dialog.attach(nil)
	v.dialog = nil
	v.cursorDirty = true
	v.dialogLines = nil
	v.drawerDragging = false
	v.focused = nil
	if e := v.returnFocus; e != nil && e.view == v {
		v.focus(e)
	}
	v.returnFocus = nil
	v.invalidate(v.root, false)
	v.fadeDialogShade(0)
	d.dialogDismissed()
}

const dialogFadeDuration = 150 * time.Millisecond

func (v *view) fadeDialogShade(target uint8) {
	if v.dialogFade != nil {
		v.dialogFade()
		v.dialogFade = nil
	}
	if v.theme.DialogBackdrop.A != 0 {
		v.dialogShade = target
		return
	}
	apply := func(shade uint8) {
		v.dialogShade = shade
		v.scrolling = nil
		if inner := v.dialogOpaqueInterior(); !inner.Empty() {
			s := v.size
			v.damage(image.Rect(s.Min.X, s.Min.Y, s.Max.X, inner.Min.Y))
			v.damage(image.Rect(s.Min.X, inner.Max.Y, s.Max.X, s.Max.Y))
			v.damage(image.Rect(s.Min.X, inner.Min.Y, inner.Min.X, inner.Max.Y))
			v.damage(image.Rect(inner.Max.X, inner.Min.Y, s.Max.X, inner.Max.Y))
		} else {
			v.damage(v.size)
		}
		v.host.Invalidate()
	}
	clock, animated := v.host.(animationClock)
	start := v.dialogShade
	// Paint the new modal state even when the previous transition never drew.
	if !animated || start == target {
		apply(target)
		return
	}
	v.dialogFade = Animate(clock, dialogFadeDuration, EaseInOut, func(progress float64) {
		shade := uint8(math.Round(float64(start) + float64(int(target)-int(start))*progress))
		if shade != v.dialogShade || progress == 1 {
			apply(shade)
		}
	})
}

// Queued invalidations may follow an input event that already presented its changes.
func (v *view) PaintIfDirty() { v.frame(false) }

func (v *view) Event(e fego.Event) {
	switch e.Kind {
	case fego.Paint:
		if v.region != nil && e.Width > 0 && e.Height > 0 && !v.size.Empty() && !v.needsLayout {
			// Repaint only what a retained window lost; a pending copy cannot reuse it.
			v.scrolling = nil
			v.damage(image.Rect(int(e.X), int(e.Y), int(e.X)+e.Width, int(e.Y)+e.Height))
			v.frame(false)
			return
		}
		v.frame(true)
	case fego.Resize:
		v.needsLayout = true
		v.frame(true)
	case fego.Focus:
		if !e.Focused {
			v.preedit = ""
			v.pressed = nil
			v.scrollDrag = nil
			v.dismissTip()
		}
		if v.focused != nil {
			v.invalidate(v.focused, false)
		}
	case fego.AccessAction:
		v.accessAction(e)
	case fego.AccessQuery:
		v.RefreshAccessibility()
	default:
		v.input(e)
	}
}
