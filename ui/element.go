// Package ui implements retained desktop controls, layout and rendering in Go.
// Build a tree once; setters and event callbacks update only the affected regions.
package ui

import (
	"image"
	"image/color"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"unicode/utf8"
	"unsafe"
)

type Color = color.RGBA

func RGB(r, g, b uint8) Color     { return Color{R: r, G: g, B: b, A: 255} }
func RGBA(r, g, b, a uint8) Color { return Color{R: r, G: g, B: b, A: a} }

// Theme maps the shadcn Neutral tokens to native sRGB colors. Accent and
// AccentText are the existing fego names for primary and primary-foreground.
type Theme struct {
	Background, Surface, Raised, Text, Muted, Border, Accent, AccentText, Danger Color
	InputBorder, Ring, Sidebar                                                   Color
	Chart                                                                        [5]Color
	FontSize                                                                     float32
	// DialogBackdrop paints a fixed scrim together with the panel. Zero keeps the default fade.
	DialogBackdrop Color
}

var Light = Theme{
	Background: RGB(255, 255, 255), Surface: RGB(255, 255, 255), Raised: RGB(245, 245, 245),
	Text: RGB(10, 10, 10), Muted: RGB(115, 115, 115), Border: RGB(229, 229, 229),
	Accent: RGB(23, 23, 23), AccentText: RGB(250, 250, 250), Danger: RGB(231, 0, 11),
	InputBorder: RGB(229, 229, 229), Ring: RGB(161, 161, 161), Sidebar: RGB(250, 250, 250),
	Chart:    [5]Color{RGB(245, 74, 0), RGB(0, 150, 137), RGB(16, 78, 100), RGB(255, 185, 0), RGB(254, 154, 0)},
	FontSize: 14,
}

var Dark = Theme{
	Background: RGB(10, 10, 10), Surface: RGB(23, 23, 23), Raised: RGB(38, 38, 38),
	Text: RGB(250, 250, 250), Muted: RGB(161, 161, 161), Border: RGBA(255, 255, 255, 26),
	Accent: RGB(229, 229, 229), AccentText: RGB(23, 23, 23), Danger: RGB(255, 100, 103),
	InputBorder: RGBA(255, 255, 255, 38), Ring: RGB(115, 115, 115), Sidebar: RGB(23, 23, 23),
	Chart:    [5]Color{RGB(20, 71, 230), RGB(0, 188, 125), RGB(254, 154, 0), RGB(173, 70, 255), RGB(255, 32, 86)},
	FontSize: 14,
}

type tone uint8

const (
	standardTone tone = iota
	mutedText
	dangerText
	sidebarSurface
	mutedSurface
	primarySurface
	primaryText
	subtleSurface
	groupSurface
	commandSurface
	sheetSurface
	suggestionSurface
	segmentSurface
	drawerSurface
	dialogSurface
)

type Align uint8

const (
	Start Align = iota
	Center
	End
	Stretch
	SpaceBetween
)

type Rect struct{ X, Y, W, H float32 }

func (r Rect) contains(x, y float32) bool { return x >= r.X && y >= r.Y && x < r.X+r.W && y < r.Y+r.H }
func (r Rect) pixels(scale float32) image.Rectangle {
	return image.Rect(int(math.Floor(float64(r.X*scale))), int(math.Floor(float64(r.Y*scale))), int(math.Ceil(float64((r.X+r.W)*scale))), int(math.Ceil(float64((r.Y+r.H)*scale))))
}
func (r Rect) intersect(o Rect) Rect {
	x, y := max(r.X, o.X), max(r.Y, o.Y)
	return Rect{x, y, max(0, min(r.X+r.W, o.X+o.W)-x), max(0, min(r.Y+r.H, o.Y+o.H)-y)}
}

type kind uint8

const (
	kBox kind = iota
	kText
	kButton
	kInput
	kCheck
	kSwitch
	kRadio
	kSlider
	kProgress
	kSelect
	kSeparator
	kList
	kTable
	kTree
	kImage
	kCanvas
	kEditor
	kRichText
	kVirtualList
	kVirtualRow
)

type direction uint8

const (
	vertical direction = iota
	horizontal
	grid
	stacked
)

type styleFlag uint8

const (
	styleBgSet styleFlag = 1 << iota
	styleFgSet
	styleBorderSet
	styleBold
	styleFillW
	styleFillH
	styleCard
	styleClip
)

type style struct {
	w, h, minW, minH, maxW, maxH, grow float32
	padding                            [4]float32
	gap, radius, font                  float32
	columns                            int32
	bg, fg, border                     Color
	align, justify                     Align
	dir                                direction
	tone                               tone
	button                             buttonStyle
	icon                               controlIcon
	flags                              styleFlag
}

func (s *style) has(flag styleFlag) bool { return s.flags&flag != 0 }

type elementFlag uint8

const (
	flagDisabled elementFlag = 1 << iota
	flagHidden
	flagPrimary
	flagSelectableText
	flagScrollable
	flagPlainMarkdown
	flagMarkdownTarget
)

// Element is owned by one view. Mutate it on the UI thread; use Window.Update
// when data arrives from a goroutine. Children cannot be shared between parents.
type Element struct {
	parent             *Element
	view               *view
	*widget            // control state; layout-only elements share noWidget
	onClick            func()
	children           []*Element
	text               string
	id                 uint64
	style              style
	rect, clip         Rect
	layoutY            float32
	scroll, contentH   float32
	measuredHeight     float32 // retained virtual row
	measureGen         uint32
	measureW, measureH float32
	rowIndex           int32 // retained virtual row
	kind               kind
	flags              elementFlag
}

func (e *Element) has(flag elementFlag) bool { return e.flags&flag != 0 }

func (e *Element) setFlag(flag elementFlag, on bool) {
	if on {
		e.flags |= flag
	} else {
		e.flags &^= flag
	}
}

// widget holds state used by controls but not by plain boxes and labels.
type widget struct {
	*inputState
	*richState
	*canvasState
	*tableState
	*treeState
	busy                    *busyIndicator
	wrap                    *wrappedLabel
	virtual                 *VirtualListView
	interval                *RangeSliderView
	onToggle                func(bool)
	onValue                 func(float64)
	onSelect                func(int)
	rowText                 func(int) string
	label, tooltip          string
	options                 []string
	value, minimum, maximum float64
	selected, count         int
	checked, currentPage    bool
	pagination              pageControl
}

type canvasState struct {
	bitmap     image.Image
	draw       func(*Painter)
	onPoint    func(float32, float32)
	onHover    func(float32, float32)
	onNavigate func(string)
}

type richState struct {
	richWrap *richWrap
	onLink   func(string)
	spans    []Span
}

type inputState struct {
	editor                                               *editorState
	inputWrap                                            *inputWrap
	onChange                                             func(string)
	submit                                               func()
	placeholder, floatingLabel                           string
	undo                                                 []textUndo
	cursor, anchor                                       int
	undoBytes, otpLength                                 int
	scrollX                                              float32
	multiline, password, readOnly, persistentPlaceholder bool
}

// Only tables and trees retain row storage and ordering state.
type tableState struct {
	columns []ColumnDef
	rows    [][]string
	order   []int
}

type treeState struct {
	tree        []*TreeNode
	visibleTree []treeRow
	expanded    map[*TreeNode]bool
}

// Shared defaults are read-only. Setters that work on arbitrary elements
// must acquire private state before writing through an embedded pointer.
var (
	noInput  inputState
	noRich   richState
	noCanvas canvasState
	noWidget = widget{selected: -1, inputState: &noInput, richState: &noRich, canvasState: &noCanvas}
)

func (e *Element) own() *widget {
	if e.widget == &noWidget {
		e.widget = &widget{selected: -1, inputState: &noInput, richState: &noRich, canvasState: &noCanvas}
	}
	return e.widget
}

func (e *Element) ownInput() *inputState {
	if e.inputState == &noInput {
		e.own().inputState = &inputState{}
	}
	return e.inputState
}

func (e *Element) ownCanvas() *canvasState {
	if e.widget == &noWidget {
		// Canvases, images and navigation buttons can acquire both at once.
		w := new(struct {
			widget
			state canvasState
		})
		w.selected, w.inputState, w.richState, w.canvasState = -1, &noInput, &noRich, &w.state
		e.widget = &w.widget
	} else if e.canvasState == &noCanvas {
		e.canvasState = &canvasState{}
	}
	return e.canvasState
}

var elementIDs atomic.Uint64

func element(k kind) *Element {
	e := &Element{id: elementIDs.Add(1) << 32, kind: k, style: style{radius: 8, align: Stretch}, widget: &noWidget}
	switch k {
	case kBox, kText, kSeparator, kButton, kVirtualRow, kImage, kCanvas:
	case kInput, kEditor:
		// Keep each control's widget and its private state in one allocation.
		w := new(struct {
			widget
			state inputState
		})
		w.selected, w.richState, w.inputState, w.canvasState = -1, &noRich, &w.state, &noCanvas
		e.widget = &w.widget
	case kRichText:
		w := new(struct {
			widget
			state richState
		})
		w.selected, w.richState, w.inputState, w.canvasState = -1, &w.state, &noInput, &noCanvas
		e.widget = &w.widget
	default:
		e.own()
	}
	return e
}
func Box(children ...*Element) *Element    { return element(kBox).Children(children...) }
func Column(children ...*Element) *Element { return Box(children...).Gap(12) }
func Row(children ...*Element) *Element {
	e := Box(children...).Gap(10)
	e.style.dir = horizontal
	e.style.align = Center
	return e
}

// Stack lays out children in the same space, painting later children on top.
// FillWidth and FillHeight stretch each child. AlignItems aligns horizontally
// and Justify aligns vertically when a child has a smaller natural size.
func Stack(children ...*Element) *Element {
	e := Box(children...)
	e.style.dir = stacked
	e.style.align = Start
	return e
}
func Grid(columns int, children ...*Element) *Element {
	if columns < 1 {
		panic("ui: grid needs at least one column")
	}
	e := Box(children...).Gap(12)
	e.style.dir = grid
	e.style.columns = int32(min(columns, math.MaxInt32))
	return e
}

// CardShadowHeight is the space in logical pixels below a Card that its
// parent needs to leave unclipped to show the full shadow.
const CardShadowHeight = 6

func Card(children ...*Element) *Element {
	e := Column(children...).Padding(24).Radius(14).Gap(24)
	e.style.flags |= styleCard
	return e
}

// ScrollView clips one retained content tree and scrolls it vertically.
func ScrollView(content *Element) *Element {
	e := Box(content).Clip()
	e.flags |= flagScrollable
	return e
}
func Text(s string) *Element { e := element(kText); e.text = s; return e }

// WrappedText creates a label that reflows when its available width changes.
func WrappedText(s string) *Element {
	e := Text(s).FillWidth()
	e.own().wrap = &wrappedLabel{}
	return e
}

// SelectableText allows a reader to select and copy the text in this element
// and its label descendants, including formatted Markdown.
func (e *Element) SelectableText() *Element {
	e.flags |= flagSelectableText
	e.touch(false)
	return e
}
func Button(s string, click func()) *Element {
	e := element(kButton).Radius(8)
	e.text = s
	e.onClick = click
	return e
}
func PrimaryButton(s string, click func()) *Element {
	e := Button(s, click)
	e.flags |= flagPrimary
	return e
}
func TextInput(s string) *Element {
	e := element(kInput)
	e.text = s
	e.own().cursor = utf8.RuneCountInString(s)
	e.own().anchor = e.cursor
	return e
}
func TextArea(s string) *Element   { e := TextInput(s); e.own().multiline = true; return e.Height(120) }
func CodeEditor(s string) *Element { e := TextArea(s); e.kind = kEditor; return e.Height(240) }
func Checkbox(s string, checked bool) *Element {
	e := element(kCheck)
	e.text = s
	e.own().checked = checked
	return e
}
func Switch(s string, checked bool) *Element { e := Checkbox(s, checked); e.kind = kSwitch; return e }
func Radio(s string, checked bool) *Element  { e := Checkbox(s, checked); e.kind = kRadio; return e }
func Slider(value, low, high float64) *Element {
	if math.IsNaN(low) || math.IsNaN(high) || math.IsInf(low, 0) || math.IsInf(high, 0) || low >= high {
		panic("ui: invalid slider range")
	}
	e := element(kSlider)
	e.own().minimum, e.own().maximum = low, high
	return e.SetValue(value)
}
func Progress(value float64) *Element {
	e := element(kProgress)
	e.own().maximum = 1
	return e.SetValue(value)
}
func Select(options []string, selected int) *Element {
	e := element(kSelect)
	e.own().options = append([]string(nil), options...)
	e.SetSelected(selected)
	return e
}
func Separator() *Element { return element(kSeparator).Height(1) }

// List obtains visible labels on demand. Call Refresh after changing provider data.
func List(count int, text func(int) string) *Element {
	if count < 0 || text == nil {
		panic("ui: invalid list source")
	}
	e := element(kList)
	e.own().count = count
	e.own().rowText = text
	return e.Height(240)
}

type ColumnDef struct {
	Title string
	Width float32
}

func Table(columns []ColumnDef, rows [][]string) *Element {
	e := element(kTable)
	e.widget.tableState = &tableState{columns: append([]ColumnDef(nil), columns...), rows: rows}
	return e.Height(260)
}

type TreeNode struct {
	Label    string
	Children []*TreeNode
}
type treeRow struct {
	node  *TreeNode
	depth int
}

func Tree(nodes ...*TreeNode) *Element {
	e := element(kTree)
	e.widget.treeState = &treeState{tree: nodes, expanded: make(map[*TreeNode]bool)}
	e.rebuildTree()
	return e.Height(240)
}
func Image(img image.Image) *Element {
	e := element(kImage)
	if img != nil {
		e.ownCanvas().bitmap = img
	}
	return e
}

// Canvas invokes draw with a painter valid for the duration of the callback.
func Canvas(width, height float32, draw func(*Painter)) *Element {
	e := element(kCanvas)
	if draw != nil {
		e.ownCanvas().draw = draw
	}
	return e.Size(width, height)
}

type Span struct {
	Text   string
	Color  Color
	Bold   bool
	Link   string
	Italic bool
}

func RichText(spans ...Span) *Element {
	e := element(kRichText)
	e.own().spans = append([]Span(nil), spans...)
	// Accessibility reuses the immutable plain text instead of joining spans every frame.
	var text strings.Builder
	for _, span := range spans {
		text.WriteString(span.Text)
	}
	e.text = text.String()
	return e
}

func (e *Element) Children(children ...*Element) *Element {
	var retained map[*Element]bool
	if len(children) > 8 {
		retained = make(map[*Element]bool, len(children))
	}
	for i, c := range children {
		if c == nil || c == e || (c.parent != nil && c.parent != e) || (c.view != nil && c.parent != e) {
			panic("ui: child must have one parent")
		}
		if retained != nil {
			if retained[c] {
				panic("ui: child must have one parent")
			}
			retained[c] = true
		} else {
			for j := range i {
				if children[j] == c {
					panic("ui: child must have one parent")
				}
			}
		}
		for p := e; p != nil; p = p.parent {
			if p == c {
				panic("ui: cyclic widget tree")
			}
		}
	}
	for _, c := range e.children {
		if retained != nil {
			if retained[c] {
				continue
			}
		} else if slices.Contains(children, c) {
			continue
		}
		if e.view != nil {
			e.view.forget(c)
		}
		c.parent = nil
		c.attach(nil)
	}
	if len(children) == 0 {
		e.children = nil
	} else {
		e.children = append([]*Element(nil), children...)
	}
	for _, c := range children {
		if c.parent == e {
			continue
		}
		c.parent = e
		c.attach(e.view)
	}
	e.touch(true)
	return e
}
func (e *Element) Append(children ...*Element) *Element {
	if len(children) == 0 {
		return e
	}
	var seen map[*Element]bool
	if len(children) > 8 {
		seen = make(map[*Element]bool, len(children))
	}
	for i, c := range children {
		if c == nil || c == e || c.parent != nil || c.view != nil {
			panic("ui: child must have one parent")
		}
		if seen != nil {
			if seen[c] {
				panic("ui: child must have one parent")
			}
			seen[c] = true
		} else {
			for j := range i {
				if children[j] == c {
					panic("ui: child must have one parent")
				}
			}
		}
	}
	for p := e; p != nil; p = p.parent {
		if seen != nil {
			if seen[p] {
				panic("ui: cyclic widget tree")
			}
		} else {
			for _, c := range children {
				if p == c {
					panic("ui: cyclic widget tree")
				}
			}
		}
	}
	for _, c := range children {
		c.parent = e
		c.attach(e.view)
	}
	e.children = append(e.children, children...)
	e.touch(true)
	return e
}
func (e *Element) attach(v *view) {
	if e.busy != nil && e.view != v {
		e.busy.stop()
	}
	e.view = v
	for _, c := range e.children {
		c.attach(v)
	}
}

// Reuse bounded provider data while scrolling; Refresh invalidates these labels.
func (e *Element) listText(row int) string {
	v := e.view
	id := [2]uint64{e.id, uint64(row)}
	if label, ok := v.rowLabels[id]; ok {
		if e.kind != kTable || matchesRowLabel(label, e.rows[row]) {
			return label
		}
	}
	var label string
	if e.kind == kTable {
		label = strings.Join(e.rows[row], ", ")
	} else {
		label = e.rowText(row)
	}
	if len(label) <= 1024 {
		if v.rowLabels == nil {
			v.rowLabels = make(map[[2]uint64]string)
		}
		if len(v.rowLabels) >= 64 {
			clear(v.rowLabels)
		}
		if e.kind == kList {
			label = strings.Clone(label)
		}
		v.rowLabels[id] = label
	}
	return label
}

func (e *Element) clearRowLabels() {
	if e.view != nil {
		for id := range e.view.rowLabels {
			if id[0] == e.id {
				delete(e.view.rowLabels, id)
			}
		}
	}
}

// Reuse the accessible label even when a table's caller edits a supplied slice.
func matchesRowLabel(label string, cells []string) bool {
	for i, cell := range cells {
		if i > 0 {
			var ok bool
			label, ok = strings.CutPrefix(label, ", ")
			if !ok {
				return false
			}
		}
		var ok bool
		label, ok = strings.CutPrefix(label, cell)
		if !ok {
			return false
		}
	}
	return label == ""
}

func (e *Element) touch(layout bool) {
	if e.view != nil {
		e.view.invalidate(e, layout)
	}
}
func (e *Element) SetText(s string) *Element {
	if e.kind == kInput && e.otpLength > 0 {
		s = otpDigits(s, e.otpLength)
	}
	if e.text != s {
		variable := e.kind == kText || e.kind == kButton || e.kind == kCheck || e.kind == kSwitch || e.kind == kRadio
		layout := variable && (e.style.w == 0 || e.wrap != nil)
		if !layout && e.kind == kText && e.style.h == 0 && e.view != nil && e.view.dialog != nil {
			for parent := e.parent; parent != nil; parent = parent.parent {
				if parent == e.view.dialog {
					layout = true
					break
				}
			}
		}
		if variable && !layout && e.style.h == 0 && e.view != nil {
			_, before := e.view.text.Measure(e.text, e.view.font(e), e.style.has(styleBold))
			_, after := e.view.text.Measure(s, e.view.font(e), e.style.has(styleBold))
			layout = layout || before != after
		}
		previousText := e.text
		trimPrefix := e.scrollX == 0 && e.anchor == e.cursor
		e.text = s
		if e.editor != nil {
			e.editor.stale = true
			e.editor.extra, e.editor.folds = nil, nil
		}
		if e.kind == kInput || e.kind == kEditor {
			n := utf8.RuneCountInString(s)
			e.own().cursor = min(e.cursor, n)
			e.own().anchor = min(e.anchor, n)
			e.own().undo = nil
			e.own().undoBytes = 0
			if e.scroll > 0 {
				e.scroll = min(e.scroll, e.maxScroll())
			}
			e.own().scrollX = 0
		}
		if e.kind == kInput {
			e.touchInputText(previousText, trimPrefix)
		} else {
			e.touch(layout)
		}
	}
	return e
}
func (e *Element) Text() string { return e.text }

func (e *Element) touchInputText(previousText string, trimPrefix bool) {
	v := e.view
	if v == nil {
		return
	}
	if e.kind != kInput || e.multiline || e.otpLength > 0 || v.needsLayout || v.size.Empty() {
		e.touch(false)
		return
	}
	// The input's border and background are independent of its text.
	v.accessDirty = true
	v.scrolling = nil
	inner := v.inputInner(e)
	if !e.password {
		before, after := previousText, e.text
		if before == "" {
			before = e.emptyFieldText()
		}
		if after == "" {
			after = e.emptyFieldText()
		}
		trimPrefix = trimPrefix && v.focused != e && previousText != "" && e.text != ""
		inner = v.changedTextBox(inner, before, after, v.font(e), trimPrefix)
	}
	v.damage(inner.intersect(e.clip).pixels(v.scale))
	if e.floatingLabel != "" && (previousText == "") != (e.text == "") {
		v.damageFloatingTitle(e)
	}
	v.host.Invalidate()
}

// Include fractional origins, glyph bearings and the caret. Unknown or
// complex text keeps the full control clip.
func (v *view) changedTextBox(box Rect, before, after string, font float32, trimPrefix bool) Rect {
	if left, right, ok := v.text.EditBounds(before, after, font*v.scale, trimPrefix); ok {
		end := min(box.W, float32(right+1)/v.scale+2)
		start := min(end, max(0, float32(left-1)/v.scale-2))
		box.X += start
		box.W = end - start
	}
	return box
}

func (e *Element) SetChecked(checked bool) *Element {
	if e.checked == checked {
		return e
	}
	e.own().checked = checked
	v := e.view
	if v == nil {
		return e
	}
	r := e.rect
	switch e.kind {
	case kCheck, kRadio:
		r = Rect{r.X, r.Y + r.H/2 - 8, 16, 16}
	case kSwitch:
		r = switchTrack(r)
	default:
		e.touch(false)
		return e
	}
	damage := r.intersect(e.clip).pixels(v.scale)
	if damage.Empty() {
		e.touch(false)
		return e
	}
	v.accessDirty = true
	v.scrolling = nil
	v.damage(damage)
	v.host.Invalidate()
	return e
}
func (e *Element) Checked() bool { return e.checked }
func (e *Element) SetValue(v float64) *Element {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		panic("ui: value must be finite")
	}
	v = max(e.minimum, min(e.maximum, v))
	if e.kind == kSlider && e.interval != nil {
		v = min(e.interval.high, v)
	}
	if e.value != v {
		previous := e.value
		e.own().value = v
		if e.kind == kProgress || e.kind == kSlider {
			e.damageValue(previous, v)
		} else {
			e.touch(false)
		}
	}
	return e
}

// Only the moving thumb and the changed end of the filled track need painting.
func (e *Element) damageValue(previous, value float64) {
	v, r := e.view, e.rect
	if v == nil {
		return
	}
	if v.size.Empty() || v.needsLayout || r.W <= 16 || v.scale < 1 {
		e.touch(false)
		return
	}
	from, to := r.X+float32(previous)*r.W, r.X+float32(value)*r.W
	margin := r.H/2 + 2
	if e.kind == kSlider {
		from = r.X + 8 + sliderFraction(e, previous)*(r.W-16)
		to = r.X + 8 + sliderFraction(e, value)*(r.W-16)
		margin = 10
		r.Y += max(0, r.H/2-margin)
		r.H = min(r.H, margin*2)
	} else if min(from, to)-r.X < r.H {
		// The radius of a short fill also changes its left cap.
		from, to = r.X, max(from, to)
	}
	start, end := min(from, to)-margin, max(from, to)+margin
	v.accessDirty = true
	v.scrolling = nil
	v.damage(Rect{start, r.Y, end - start, r.H}.pixels(v.scale))
	v.host.Invalidate()
}

func (e *Element) Value() float64 { return e.value }
func (e *Element) SetSelected(i int) *Element {
	if e.kind == kSelect && (i < -1 || i >= len(e.options)) {
		panic("ui: selection outside options")
	}
	if e.selected != i {
		old := e.selected
		e.own().selected = i
		if v := e.view; v != nil && e.rowCount() > 0 {
			v.accessDirty = true
			if v.scrolling == nil || v.scrolling.element != e {
				v.scrolling = nil
				v.damage(e.rowPixels(old, v.scale))
				v.damage(e.rowPixels(i, v.scale))
				v.host.Invalidate()
			}
		} else if e.kind == kSelect && e.floatingLabel != "" && v != nil && !v.needsLayout && !v.size.Empty() {
			frame := e.rect
			if e.captionControl() != nil {
				frame = floatingFrame(frame)
			}
			v.accessDirty = true
			v.scrolling = nil
			before, _ := e.selectLabel(old)
			after, _ := e.selectLabel(i)
			box := v.changedTextBox(selectTextBox(frame), before, after, v.font(e), false)
			v.damage(box.intersect(e.clip).pixels(v.scale))
			if e.hasOptionText(old) != e.hasOptionText(i) {
				v.damageFloatingTitle(e)
			}
			v.host.Invalidate()
		} else {
			e.touch(false)
		}
	}
	return e
}
func (e *Element) Selected() int { return e.selected }
func (e *Element) SetRows(rows [][]string) *Element {
	w := e.own()
	if w.tableState == nil {
		w.tableState = &tableState{}
	}
	w.rows = rows
	e.clearRowLabels()
	e.own().order = nil
	e.own().selected = -1
	e.scroll = 0
	e.touch(false)
	return e
}
func (e *Element) SetCount(n int) *Element {
	if n < 0 {
		panic("ui: negative list length")
	}
	e.own().count = n
	e.clearRowLabels()
	e.own().selected = min(e.selected, n-1)
	e.scroll = min(e.scroll, e.maxScroll())
	e.touch(false)
	return e
}
func (e *Element) Width(w float32) *Element     { e.style.w = w; e.touch(true); return e }
func (e *Element) Height(h float32) *Element    { e.style.h = h; e.touch(true); return e }
func (e *Element) Size(w, h float32) *Element   { e.style.w, e.style.h = w, h; e.touch(true); return e }
func (e *Element) MinWidth(w float32) *Element  { e.style.minW = w; e.touch(true); return e }
func (e *Element) MinHeight(h float32) *Element { e.style.minH = h; e.touch(true); return e }
func (e *Element) MaxWidth(w float32) *Element  { e.style.maxW = w; e.touch(true); return e }
func (e *Element) MaxHeight(h float32) *Element { e.style.maxH = h; e.touch(true); return e }
func (e *Element) Grow(weight float32) *Element { e.style.grow = weight; e.touch(true); return e }
func (e *Element) Fill() *Element {
	e.style.flags |= styleFillW | styleFillH
	e.touch(true)
	return e
}
func (e *Element) FillWidth() *Element { e.style.flags |= styleFillW; e.touch(true); return e }
func (e *Element) FillHeight() *Element {
	e.style.flags |= styleFillH
	e.touch(true)
	return e
}
func (e *Element) Gap(gap float32) *Element { e.style.gap = gap; e.touch(true); return e }
func (e *Element) Padding(values ...float32) *Element {
	switch len(values) {
	case 1:
		e.style.padding = [4]float32{values[0], values[0], values[0], values[0]}
	case 2:
		e.style.padding = [4]float32{values[0], values[1], values[0], values[1]}
	case 4:
		copy(e.style.padding[:], values)
	default:
		panic("ui: Padding takes 1, 2 or 4 values")
	}
	e.touch(true)
	return e
}
func (e *Element) Radius(radius float32) *Element { e.style.radius = radius; e.touch(false); return e }
func (e *Element) Background(c Color) *Element {
	if !e.style.has(styleBgSet) || e.style.bg != c {
		e.style.bg = c
		e.style.flags |= styleBgSet
		e.touch(false)
	}
	return e
}

// Muted uses the active theme's muted foreground color.
func (e *Element) Muted() *Element {
	e.style.tone = mutedText
	e.style.flags &^= styleFgSet
	e.touch(false)
	return e
}

func (e *Element) TextColor(c Color) *Element {
	e.style.fg = c
	e.style.flags |= styleFgSet
	e.touch(false)
	return e
}
func (e *Element) Border(c Color) *Element {
	e.style.border = c
	e.style.flags |= styleBorderSet
	e.touch(false)
	return e
}
func (e *Element) FontSize(size float32) *Element  { e.style.font = size; e.touch(true); return e }
func (e *Element) Bold() *Element                  { e.style.flags |= styleBold; e.touch(true); return e }
func (e *Element) AlignItems(align Align) *Element { e.style.align = align; e.touch(true); return e }
func (e *Element) Justify(align Align) *Element    { e.style.justify = align; e.touch(true); return e }
func (e *Element) Center() *Element {
	e.style.justify, e.style.align = Center, Center
	e.touch(true)
	return e
}
func (e *Element) Clip() *Element { e.style.flags |= styleClip; e.touch(false); return e }
func (e *Element) Disabled(disabled bool) *Element {
	if e.has(flagDisabled) != disabled {
		if e.view != nil {
			e.view.cursorDirty = true
		}
		if disabled && e.view != nil {
			e.view.forget(e)
		}
		e.setFlag(flagDisabled, disabled)
		e.touch(false)
	}
	return e
}
func (e *Element) Hidden(hidden bool) *Element {
	if e.has(flagHidden) != hidden {
		if hidden && e.view != nil {
			e.view.forget(e)
		}
		e.setFlag(flagHidden, hidden)
		e.touch(true)
	}
	return e
}
func (e *Element) Placeholder(s string) *Element {
	e.ownInput().placeholder = s
	e.touch(false)
	return e
}

// ReadOnly keeps a text field selectable and copyable while preventing user edits.
func (e *Element) ReadOnly(on bool) *Element {
	e.ownInput().readOnly = on
	e.touch(false)
	return e
}

// ContainsFocus reports whether this element or its descendants have keyboard focus.
func (e *Element) ContainsFocus() bool {
	return e.view != nil && within(e.view.focused, e)
}

func (e *Element) Password(secret bool) *Element {
	e.ownInput().password = secret
	e.touch(false)
	return e
}
func (e *Element) Label(s string) *Element {
	if e.widget == nil {
		e.widget = &noWidget
	}
	if e.label != s {
		e.own().label = s
	}
	e.touch(false)
	return e
}

// OnSubmit invokes fn when Enter is pressed in a single-line text field.
func (e *Element) OnSubmit(fn func()) *Element {
	if e.kind != kInput || e.multiline {
		panic("ui: OnSubmit requires a single-line text input")
	}
	e.own().submit = fn
	return e
}

func (e *Element) OnClick(fn func()) *Element        { e.onClick = fn; return e }
func (e *Element) OnChange(fn func(string)) *Element { e.ownInput().onChange = fn; return e }
func (e *Element) OnToggle(fn func(bool)) *Element   { e.own().onToggle = fn; return e }
func (e *Element) OnValue(fn func(float64)) *Element { e.own().onValue = fn; return e }
func (e *Element) OnSelect(fn func(int)) *Element    { e.own().onSelect = fn; return e }
func (e *Element) OnLink(fn func(string)) *Element {
	e.flags &^= flagMarkdownTarget
	if e.richState == &noRich {
		if fn == nil {
			return e
		}
		e.own().richState = &richState{}
	}
	e.onLink = fn
	return e
}
func (e *Element) Bounds() Rect { return e.rect }
func (e *Element) Refresh() {
	if e.view != nil {
		clear(e.view.rowLabels)
	}
	e.touch(false)
}

func (e *Element) paintPadding(scale float32) int {
	padding := float32(3)
	if e.style.has(styleCard) {
		padding = CardShadowHeight
	}
	return max(4, int(math.Ceil(float64(padding*scale))))
}

// The visible rows keep the nodes alive. These keys are only used for
// equality, never converted back to pointers or retained across rebuilds.
type treeNodeSet []uintptr

func (s treeNodeSet) insert(node *TreeNode) bool {
	key := uintptr(unsafe.Pointer(node))
	mask := len(s) - 1
	// Mix the aligned addresses before indexing the power-of-two table.
	i := int(uint64(key)*0x9e3779b97f4a7c15>>32) & mask
	for s[i] != 0 {
		if s[i] == key {
			return false
		}
		i = (i + 1) & mask
	}
	s[i] = key
	return true
}

// Use a wider intermediate so even large tables on 32-bit platforms
// have the same 65% load limit.
func treeNodeLimit(slots int) int { return int(int64(slots) * 13 / 20) }

func (s *treeNodeSet) add(rows []treeRow, node *TreeNode, remaining int) bool {
	if len(rows) < 32 {
		for _, row := range rows {
			if row.node == node {
				return false
			}
		}
		return true
	}
	if len(rows) >= treeNodeLimit(len(*s)) {
		// Include known siblings in the estimate and keep load at most 65%.
		size := max(64, len(*s)*2)
		for treeNodeLimit(size) < len(rows)+remaining {
			size *= 2
		}
		*s = make(treeNodeSet, size)
		for _, row := range rows {
			s.insert(row.node)
		}
	}
	return s.insert(node)
}

func (e *Element) rebuildTree() {
	old := e.visibleTree
	rows := old[:0]
	if cap(rows) < len(e.tree) {
		rows = make([]treeRow, 0, len(e.tree))
	}
	var seen treeNodeSet
	var walk func([]*TreeNode, int)
	walk = func(nodes []*TreeNode, depth int) {
		for i, n := range nodes {
			if n == nil || !seen.add(rows, n, len(nodes)-i) {
				panic("ui: tree nodes must be non-nil and have one parent")
			}
			rows = append(rows, treeRow{n, depth})
			if e.expanded[n] {
				rows = slices.Grow(rows, len(n.Children))
				walk(n.Children, depth+1)
			}
		}
	}
	walk(e.tree, 0)
	if cap(rows) > max(256, len(rows)*4) {
		rows = slices.Clone(rows)
	} else if len(rows) < len(old) {
		clear(old[len(rows):])
	}
	e.visibleTree = rows
}
