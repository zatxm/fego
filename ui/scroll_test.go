package ui

import (
	"bytes"
	"fmt"
	"image"
	"image/draw"
	"math"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zatxm/fego/v26"
)

type scrollScreen struct {
	*Tester
	screen           *image.RGBA
	supported        bool
	copies, uploaded int
	nodes            []fego.AccessNode
}

func (h *scrollScreen) SetAccessibility(nodes []fego.AccessNode) {
	h.nodes = append(h.nodes[:0], nodes...)
}

func (h *scrollScreen) Present(img *image.RGBA, damage []image.Rectangle) {
	h.Tester.Present(img, damage)
	if h.screen == nil || h.screen.Rect != img.Rect {
		h.screen = image.NewRGBA(img.Rect)
	}
	for _, r := range damage {
		draw.Draw(h.screen, r, img, r.Min, draw.Src)
		h.uploaded += r.Dx() * r.Dy()
	}
}
func (h *scrollScreen) ScrollPixels(r image.Rectangle, delta image.Point) bool {
	if !h.supported {
		return false
	}
	h.copies++
	movePixels(h.screen, r, delta.Y)
	return true
}
func newScrollScreen(doc *Document, scale float32, supported bool) *scrollScreen {
	h := &scrollScreen{Tester: &Tester{Document: doc, Width: 640, Height: 460, Scale: scale}, supported: supported}
	doc.Mount(h)
	doc.live.frame(false)
	return h
}
func checkScrollPixels(t *testing.T, h *scrollScreen) {
	t.Helper()
	actual := bytes.Clone(h.img.Pix)
	nodes := slices.Clone(h.nodes)
	type geometry struct {
		e          *Element
		rect, clip Rect
	}
	var before []geometry
	var collect func(*Element)
	collect = func(e *Element) {
		before = append(before, geometry{e, e.rect, e.clip})
		for _, child := range e.children {
			collect(child)
		}
	}
	collect(h.Document.root)
	if !bytes.Equal(actual, h.screen.Pix) {
		t.Fatal("native copy + upload differs from backing image")
	}
	h.Document.live.needsLayout = true
	h.Document.live.frame(false)
	for _, old := range before {
		if old.rect != old.e.rect || old.clip != old.e.clip {
			t.Fatalf("cached geometry differs kind=%v text=%q rect=%v/%v clip=%v/%v", old.e.kind, old.e.text, old.rect, old.e.rect, old.clip, old.e.clip)
		}
	}
	if !slices.Equal(nodes, h.nodes) {
		t.Fatal("scroll accessibility differs from full layout")
	}
	if !bytes.Equal(actual, h.img.Pix) {
		for y := 0; y < h.img.Rect.Dy(); y++ {
			for x := 0; x < h.img.Rect.Dx(); x++ {
				i := h.img.PixOffset(x, y)
				if !bytes.Equal(actual[i:i+4], h.img.Pix[i:i+4]) {
					t.Fatalf("scroll differs at %d,%d: %v vs %v", x, y, actual[i:i+4], h.img.Pix[i:i+4])
				}
			}
		}
	}
}
func TestEditorReusesScrollPixels(t *testing.T) {
	for _, scale := range []float32{1, 1.25, 2} {
		e := CodeEditor(strings.Repeat("First line 中文\nSecond line\n", 200)).Fill()
		host := newScrollScreen(View(e), scale, true)
		host.Send(fego.Event{Kind: fego.Scroll, X: 120 * scale, Y: 140 * scale, DY: 40 * scale})
		// Only a power-of-two scale shifts logically positioned text exactly.
		if want := map[bool]int{true: 1, false: 0}[powerOfTwo(scale)]; host.copies != want {
			t.Fatalf("editor at %.2f copied %d times, want %d", scale, host.copies, want)
		}
		checkScrollPixels(t, host)
		host.Send(fego.Event{Kind: fego.Scroll, X: 120 * scale, Y: 140 * scale, DY: -16 * scale})
		checkScrollPixels(t, host)
		host.Close()
	}
}

func TestScrollingMatchesFullRepaint(t *testing.T) {
	for _, scale := range []float32{1, 1.25, 2} {
		for _, supported := range []bool{false, true} {
			for _, kind := range []string{"list", "table", "tree"} {
				t.Run(fmt.Sprint(kind, scale, supported), func(t *testing.T) {
					var rows *Element
					switch kind {
					case "list":
						rows = List(1000, func(i int) string { return fmt.Sprintf("Row %d 中文\nclipped", i) })
					case "table":
						data := make([][]string, 1000)
						for i := range data {
							data[i] = []string{fmt.Sprint(i), "汉字 table"}
						}
						rows = Table([]ColumnDef{{Title: "ID", Width: 70}, {Title: "Value"}}, data)
					case "tree":
						nodes := make([]*TreeNode, 1000)
						for i := range nodes {
							nodes[i] = &TreeNode{Label: fmt.Sprintf("Tree %d", i)}
						}
						rows = Tree(nodes...)
					}
					rows.Fill().SetSelected(2)
					doc := View(Column(rows).Padding(7))
					h := newScrollScreen(doc, scale, supported)
					defer h.Close()
					doc.live.focus(rows)
					h.Step()
					for _, dy := range []float32{8, 8, 48, -16, 1, -9, 700, -700, .25, 8} {
						h.Send(fego.Event{Kind: fego.Scroll, X: 40, Y: 65, DY: dy})
						checkScrollPixels(t, h)
					}
					if supported && h.copies == 0 {
						t.Fatal("copy path never used")
					}
				})
			}
		}
	}
}

func TestTableScrollLeavesFixedHeaderOutsideDamage(t *testing.T) {
	data := make([][]string, 100)
	for i := range data {
		data[i] = []string{fmt.Sprint(i)}
	}
	table := Table([]ColumnDef{{Title: "Row"}}, data).Fill()
	h := newScrollScreen(View(table), 1, true)
	defer h.Close()
	h.Send(fego.Event{Kind: fego.Scroll, X: 40, Y: 80, DY: 8})
	if h.copies != 1 {
		t.Fatal("expected retained scroll copy")
	}
	oldThumb := table.rowScrollThumb(0).pixels(h.Scale).Add(image.Pt(0, -8))
	newThumb := table.rowScrollThumb(table.scroll).pixels(h.Scale)
	if regions := h.Damage(); len(regions) != 2 || !regions[1].In(oldThumb.Union(newThumb)) {
		t.Fatalf("flat table should upload only the exposed rows and scrollbar: %v", regions)
	}
	header := int(table.Bounds().Y + table.headerHeight())
	for _, region := range h.Damage() {
		if region.Min.Y < header {
			t.Fatalf("scroll painted the fixed header: %v", region)
		}
	}
	checkScrollPixels(t, h)
	for _, offset := range []float32{2100, table.maxScroll()} {
		h.Document.live.scrollRows(table, offset)
		h.Step()
		copies := h.copies
		h.Send(fego.Event{Kind: fego.Scroll, X: 40, Y: 80, DY: -8})
		if h.copies != copies+1 {
			t.Fatal("scrollbar thumb blocked retained copying")
		}
		checkScrollPixels(t, h)
	}
}

func TestTableScrollClearsCopiedHover(t *testing.T) {
	for _, theme := range []Theme{Light, Dark} {
		rows := make([][]string, 100)
		for i := range rows {
			rows[i] = []string{fmt.Sprint(i)}
		}
		table := Table([]ColumnDef{{Title: "Row"}}, rows).Fill()
		doc := View(table).Theme(theme)
		h := newScrollScreen(doc, 1.25, true)
		h.Send(fego.Event{Kind: fego.PointerMove, X: 110, Y: 245})
		if doc.live.hoveredRow < 0 {
			t.Fatal("hover did not activate a table row")
		}
		for range 2 {
			doc.live.Event(fego.Event{Kind: fego.Scroll, X: 110, Y: 245, DY: 8 * h.Scale})
		}
		h.Step()
		if h.copies != 1 || doc.live.hoveredRow != -1 {
			t.Fatal("clearing hover blocked retained scrolling")
		}
		checkScrollPixels(t, h)
		h.Close()
	}
}

func TestListScrollCopiesEdgesOnlyOnFlatSurface(t *testing.T) {
	for _, theme := range []Theme{Light, Dark} {
		for _, style := range []string{"root", "square", "rounded"} {
			t.Run(fmt.Sprint(style, theme.Background), func(t *testing.T) {
				rows := List(100, func(i int) string { return fmt.Sprint(i) }).Fill().SetSelected(0)
				root := rows
				if style != "root" {
					root = Column(rows).Padding(9).Background(RGB(42, 50, 80))
					if style == "square" {
						rows.Radius(0)
					}
				}
				h := newScrollScreen(View(root).Theme(theme), 1.25, true)
				defer h.Close()
				h.Document.live.scrollRows(rows, 8)
				scroll := h.Document.live.scrolling
				flat := style == "square" || (style == "root" && theme.Background == theme.Surface)
				if scroll == nil || scroll.copyThumb != flat {
					t.Fatalf("unexpected copy strategy for %s", style)
				}
				h.Step()
				checkScrollPixels(t, h)
				h.Document.live.scrollRows(rows, 0)
				h.Step()
				checkScrollPixels(t, h)
			})
		}
	}
}

func TestRowSelectionDamageAndScroll(t *testing.T) {
	for _, scale := range []float32{1, 1.25, 2} {
		for _, kind := range []string{"list", "table", "tree"} {
			t.Run(fmt.Sprint(kind, scale), func(t *testing.T) {
				var rows *Element
				switch kind {
				case "list":
					rows = List(100, func(i int) string { return fmt.Sprint(i) })
				case "table":
					data := make([][]string, 100)
					for i := range data {
						data[i] = []string{fmt.Sprint(i)}
					}
					rows = Table([]ColumnDef{{Title: "Row"}}, data)
				case "tree":
					nodes := make([]*TreeNode, 100)
					for i := range nodes {
						nodes[i] = &TreeNode{Label: fmt.Sprint(i)}
					}
					nodes[0].Children = []*TreeNode{{Label: "child"}}
					rows = Tree(nodes...)
				}
				h := newScrollScreen(View(rows.Fill()), scale, true)
				defer h.Close()
				header, height := rows.headerHeight(), rows.rowHeight()
				h.Click(50, header+height/2)
				checkScrollPixels(t, h) // Includes expanding the first tree row.
				before := h.uploaded
				h.Click(50, header+height*1.5)
				if delta := h.uploaded - before; delta <= 0 || delta > h.Width*int(2*height*scale+2) {
					t.Fatalf("click uploaded %d pixels", delta)
				}
				checkScrollPixels(t, h)
				h.Key("ArrowDown", false, false) // Changes focus appearance.
				before = h.uploaded
				h.Key("ArrowDown", false, false)
				if delta := h.uploaded - before; delta <= 0 || delta > h.Width*int(2*height*scale+2) {
					t.Fatalf("key uploaded %d pixels", delta)
				}
				checkScrollPixels(t, h)

				v := h.Document.live
				// Queue two offsets and two selections before a single paint.
				copies := h.copies
				v.scrollRows(rows, 8)
				rows.SetSelected(4)
				v.scrollRows(rows, 16)
				rows.SetSelected(2)
				h.Step()
				if h.copies != copies+1 {
					t.Fatal("queued changes lost the scroll copy")
				}
				checkScrollPixels(t, h)

				lastVisible := int((rows.scroll+rows.rect.H-header)/height) - 1
				rows.SetSelected(lastVisible)
				h.Step()
				copies = h.copies
				h.Key("ArrowDown", false, false)
				if rows.Selected() != lastVisible+1 || rows.scroll <= 16 {
					t.Fatal("key did not reveal selection")
				}
				// A fractional physical displacement can only use a full repaint.
				if scale == 1 && copies == h.copies {
					t.Fatal("revealing an adjacent row did not copy pixels")
				}
				checkScrollPixels(t, h)
				for _, key := range []string{"End", "Home"} {
					h.Key(key, false, false)
					checkScrollPixels(t, h)
				}
			})
		}
	}
}

func TestAccessibleSelectionAfterTableSort(t *testing.T) {
	data := make([][]string, 100)
	for i := range data {
		data[i] = []string{fmt.Sprintf("%02d", 99-i)}
	}
	called := -1
	rows := Table([]ColumnDef{{Title: "Row"}}, data).Fill().OnSelect(func(i int) { called = i })
	h := newScrollScreen(View(rows), 1, true)
	defer h.Close()
	h.Click(50, 20)
	for _, row := range []int{35, 36, 36, 0} {
		h.Send(fego.Event{Kind: fego.AccessAction, AccessID: rows.id, Action: "select", Text: fmt.Sprint(row)})
		if rows.Selected() != row || called != 99-row || rows.scroll != float32(row)*rows.rowHeight() {
			t.Fatalf("selected %d, callback %d, scroll %v for row %d", rows.Selected(), called, rows.scroll, row)
		}
		checkScrollPixels(t, h)
	}
}

func TestLargeRepaintBandStorage(t *testing.T) {
	for _, width := range []int{800, 1080, 1440, 1920, 3840} {
		r := image.Rect(0, 0, width, 2160)
		rows := paintBandRows(r)
		limit := 192 << 10
		switch runtime.GOOS {
		case "linux":
			limit = 128 << 10
		case "android":
			limit = regionBandBytes
			if width <= 1440 && rows != 64 {
				t.Fatalf("width %d: %d rows splits Android tiles", width, rows)
			}
		}
		if rows < 1 || rows*width*4 > limit {
			t.Fatalf("width %d: %d rows outside the %d byte band budget", width, rows, limit)
		}
	}
}

func TestSelectionBandFitsSustainedInteraction(t *testing.T) {
	rows := List(1000, func(int) string { return "row" }).Fill()
	h := &regionScreen{scrollScreen: &scrollScreen{Tester: &Tester{Document: View(rows), Width: 800, Height: 600, Scale: 1}, supported: true}}
	v := h.Document.Mount(h).(*view)
	defer h.Close()
	v.frame(false)
	h.Key("Tab", false, false)
	h.Key("ArrowDown", false, false)
	for range 4 {
		h.Key("ArrowDown", false, false)
	}
	if n := h.bandCapacity; n < 800*72*4 || n > 800*72*4+4095 {
		t.Fatalf("two visible selected rows retained %d bytes", n)
	}
	checkRegionPixels(t, h)
}

func TestOffscreenSelectionUpdatesAccessibilityWithoutPaint(t *testing.T) {
	rows := List(100, func(i int) string { return fmt.Sprint(i) }).Fill().SetSelected(90)
	h := newScrollScreen(View(rows), 1, true)
	defer h.Close()
	h.Height = 360 // The next accessibility row starts exactly at the bottom edge.
	h.Send(fego.Event{Kind: fego.Resize})
	before := h.uploaded
	rows.SetSelected(10)
	h.Step()
	for _, n := range h.nodes {
		if n.ID == rows.id+11 && n.Selected && n.Bounds.Empty() && before == h.uploaded {
			return
		}
	}
	t.Fatal("offscreen selection should update its accessibility node without uploading pixels")
}

func TestTableSortingKeepsEqualRowsStable(t *testing.T) {
	table := Table([]ColumnDef{{Title: "Label"}}, [][]string{{"c"}, {"a"}, {"a"}, {}})
	h := NewTester(table, 300, 240)
	defer h.Close()
	h.Click(80, 20)
	if !slices.Equal(table.order, []int{3, 1, 2, 0}) {
		t.Fatalf("ascending order: %v", table.order)
	}
	h.Click(80, 20)
	if !slices.Equal(table.order, []int{0, 1, 2, 3}) {
		t.Fatalf("descending order: %v", table.order)
	}
}

func TestRangeSliderPartialRepaintMatchesFullPaint(t *testing.T) {
	for _, scale := range []float32{1, 1.25, 2} {
		slider := RangeSlider(25, 70, 0, 100)
		h := newScrollScreen(View(Column(slider.Element).Padding(14)), scale, true)
		for _, interval := range [][2]float64{{26, 72}, {40, 41}, {42, 42}, {90, 100}, {0, 20}} {
			slider.SetRange(interval[0], interval[1])
			h.Step()
			checkScrollPixels(t, h)
		}
		h.Close()
	}
}

func TestSingleLineInputEditsOnlyRepaintTextArea(t *testing.T) {
	input := TextInput("An initial value")
	h := newScrollScreen(View(Column(input).Padding(14)), 1.25, true)
	defer h.Close()
	clickElement(h.Tester, input)
	input.SetText("New")
	h.Step()
	inner := h.Document.live.inputInner(input).pixels(h.Scale)
	for _, damage := range h.Damage() {
		if !damage.In(inner) {
			t.Fatalf("text edit repainted outside the input contents: %v", damage)
		}
	}
	checkScrollPixels(t, h)
	h.Type(" text")
	checkScrollPixels(t, h)
}

func TestScrollInvalidationAndOverlayFallBack(t *testing.T) {
	rows := List(1000, func(i int) string { return fmt.Sprint(i) }).Fill()
	root := Column(rows)
	h := newScrollScreen(View(root), 1, true)
	defer h.Close()
	v := h.Document.live
	for _, change := range []func(){
		func() { rows.Refresh() },
		func() { root.Padding(12) },
		func() { h.Document.ShowToast("overlay") },
		func() { h.Document.ShowDialog(Dialog("modal", Text("content"))) },
	} {
		v.input(fego.Event{Kind: fego.Scroll, X: 40, Y: 65, DY: 8})
		change()
		before := h.copies
		h.Step()
		if h.copies != before {
			t.Fatal("stale copy survived invalidation")
		}
		checkScrollPixels(t, h)
		h.Document.CloseDialog()
		v.clearToasts()
		root.Padding(0)
		h.Step()
	}
	before := h.copies
	h.uploaded = 0
	for range 4 {
		v.input(fego.Event{Kind: fego.Scroll, X: 40, Y: 65, DY: 8})
	}
	h.Step()
	if h.copies != before+1 || h.uploaded >= h.Width*h.Height/5 {
		t.Fatalf("queued scroll copied %d times and uploaded %d pixels", h.copies-before, h.uploaded)
	}
	checkScrollPixels(t, h)
}

func TestScrollUploadsOnlyExposedPixels(t *testing.T) {
	rows := List(100000, func(i int) string { return fmt.Sprint(i) }).Fill()
	h := newScrollScreen(View(rows), 1, true)
	defer h.Close()
	h.uploaded = 0
	h.Send(fego.Event{Kind: fego.Scroll, X: 20, Y: 50, DY: 8})
	if h.uploaded >= h.Width*h.Height/5 || h.copies != 1 {
		t.Fatal("scroll uploaded too much", h.uploaded, h.copies)
	}
	checkScrollPixels(t, h)
}

func TestListLabelsRefreshAndScrolling(t *testing.T) {
	version := 0
	calls := map[int]int{}
	rows := List(100000, func(i int) string {
		calls[i]++
		if i == 0 {
			return ""
		}
		return fmt.Sprintf("version %d row %d", version, i)
	}).Fill()
	h := newScrollScreen(View(rows), 1, true)
	defer h.Close()
	checkCalls := func() {
		t.Helper()
		for row, n := range calls {
			if n != 1 {
				t.Fatalf("row %d fetched %d times in a frame", row, n)
			}
		}
	}
	checkCalls()
	clear(calls)
	h.Send(fego.Event{Kind: fego.Scroll, X: 20, Y: 50, DY: 8})
	checkCalls()
	if len(calls) > 1 {
		t.Fatal("scroll refetched retained rows", len(calls))
	}
	clear(calls)
	version++
	rows.Refresh()
	h.Step()
	checkCalls()
	for _, n := range h.nodes {
		if n.Role == "row" && n.Label != "" && !strings.HasPrefix(n.Label, "version 1 ") {
			t.Fatalf("stale accessible label: %q", n.Label)
		}
	}
	checkScrollPixels(t, h)
	v := h.Document.live
	h.Close()
	if v.rowLabels != nil {
		t.Fatal("closed list retains cached labels")
	}
}

func TestListLabelCacheBounded(t *testing.T) {
	rows := List(100000, func(i int) string {
		if i%2 == 0 {
			return strings.Repeat("x", 1025)
		}
		return fmt.Sprintf("row %d", i)
	}).Fill()
	h := newScrollScreen(View(rows), 1, true)
	defer h.Close()
	for range 10 {
		h.Send(fego.Event{Kind: fego.Scroll, X: 20, Y: 50, DY: 400})
		if len(h.Document.live.rowLabels) > 64 {
			t.Fatal("list label cache exceeded its entry budget")
		}
		for _, label := range h.Document.live.rowLabels {
			if len(label) > 1024 {
				t.Fatal("oversized label retained")
			}
		}
		checkScrollPixels(t, h)
	}
}

func TestListAndTableUpdatesKeepOtherRowLabels(t *testing.T) {
	label := "Initial list item"
	calls := 0
	list := List(1, func(i int) string { calls++; return label }).Height(80)
	table := Table([]ColumnDef{{Title: "Name"}, {Title: "Status"}}, [][]string{{"Old", "Ready"}}).Height(100)
	h := newScrollScreen(View(Column(list, table).Fill()), 1, true)
	defer h.Close()
	calls = 0
	table.SetRows([][]string{{"New", "Ready"}})
	h.Step()
	if calls != 0 || h.Document.live.rowLabels[[2]uint64{table.id, 0}] != "New, Ready" {
		t.Fatal("updating the table discarded the list text or kept stale table text")
	}
	label = "Updated list item"
	list.SetCount(1)
	if h.Document.live.rowLabels[[2]uint64{table.id, 0}] != "New, Ready" {
		t.Fatal("updating the list discarded the table text")
	}
	h.Step()
	if h.Document.live.rowLabels[[2]uint64{list.id, 0}] != label {
		t.Fatal("updating the list retained stale list text")
	}
}

func TestScrollViewCopiesMatchFullLayout(t *testing.T) {
	for _, scale := range []float32{1, 1.25, 2} {
		for _, native := range []bool{false, true} {
			for _, kind := range []string{"root", "nested-opaque", "nested-transparent", "canvas", "overlap"} {
				t.Run(fmt.Sprint(kind, scale, native), func(t *testing.T) {
					content := Column().Gap(3)
					for i := range 80 {
						content.Append(Text(fmt.Sprintf("Row %d 中文", i)).Height(28).Background(RGBA(43, uint8(i*3), 120, 83)))
					}
					scroller := ScrollView(content).Fill()
					var root *Element = scroller
					switch kind {
					case "nested-opaque":
						root = Row(Box().Width(19), scroller.Background(RGB(170, 190, 210))).Padding(7)
					case "nested-transparent":
						root = Row(Box().Width(19), scroller).Padding(7).Background(RGB(170, 190, 210))
					case "overlap":
						scroller.Background(RGB(170, 190, 210))
						root = Grid(1, scroller, Text("outside").Height(25)).Gap(-30).Fill()
					case "canvas":
						content.Append(Canvas(200, 800, func(p *Painter) { p.Rect(p.Bounds(), RGB(30, uint8(content.Bounds().Y), 100)) }))
					}
					h := newScrollScreen(View(root), scale, native)
					defer h.Close()
					for _, dy := range []float32{8, 8, -8, 1, 13.25, -.25, 200, -100, 3000, -3000, 8} {
						h.Send(fego.Event{Kind: fego.Scroll, X: 50 * scale, Y: 65 * scale, DY: dy * scale})
						checkScrollPixels(t, h)
					}
					if native && (kind == "root" || kind == "nested-opaque") && powerOfTwo(scale) && h.copies == 0 {
						t.Fatal("opaque viewport did not reuse pixels")
					}
					if (kind == "nested-transparent" || kind == "canvas" || kind == "overlap") && h.copies != 0 {
						t.Fatal("unsafe viewport copied pixels", kind, h.copies)
					}
					before := h.copies
					for range 2 {
						h.Document.live.input(fego.Event{Kind: fego.Scroll, X: 50 * scale, Y: 65 * scale, DY: 8 * scale})
					}
					h.Step()
					checkScrollPixels(t, h)
					expected := before
					if native && (kind == "root" || kind == "nested-opaque") && powerOfTwo(scale) {
						expected++
					}
					if h.copies != expected {
						t.Fatalf("queued viewport copy count %d, want %d", h.copies, expected)
					}
					scroller.Children()
					h.Step()
					if scroller.scroll != 0 || scroller.maxScroll() != 0 {
						t.Fatal("empty viewport retained scrolling")
					}
				})
			}
		}
	}
}
func TestMovePixelsContiguousAndPadded(t *testing.T) {
	for _, padded := range []bool{false, true} {
		for _, dy := range []int{-40, -8, -1, 0, 1, 8, 40} {
			parent := image.NewRGBA(image.Rect(4, 7, 79, 51))
			img := parent
			if padded {
				img = parent.SubImage(image.Rect(7, 9, 74, 49)).(*image.RGBA)
			}
			for i := range parent.Pix {
				parent.Pix[i] = byte(i * 37)
			}
			before := bytes.Clone(parent.Pix)
			want := bytes.Clone(before)
			r := img.Rect
			r.Min.Y += 2
			r.Max.Y -= 2
			dst := r.Intersect(r.Add(image.Pt(0, dy)))
			for y := dst.Min.Y; y < dst.Max.Y; y++ {
				d := img.PixOffset(dst.Min.X, y)
				s := img.PixOffset(dst.Min.X, y-dy)
				offset := parent.PixOffset(img.Rect.Min.X, img.Rect.Min.Y)
				copy(want[offset+d:offset+d+dst.Dx()*4], before[offset+s:offset+s+dst.Dx()*4])
			}
			if got := movePixels(img, r, dy); got != dst || !bytes.Equal(parent.Pix, want) {
				t.Fatal("contiguous move differs", padded, dy)
			}
		}
	}
}

func TestScrollViewLargeCoordinatesFallBack(t *testing.T) {
	content := Column(Box().Height(1<<23), Text("precision boundary 中文").Height(100), Box().Height(1000))
	scroller := ScrollView(content).Padding(7.5).Fill()
	h := newScrollScreen(View(scroller), 1, true)
	defer h.Close()
	h.Document.live.scrollRows(scroller, 8388615)
	h.Step()
	checkScrollPixels(t, h)
	before := h.copies
	h.Send(fego.Event{Kind: fego.Scroll, X: 100, Y: 100, DY: 1})
	checkScrollPixels(t, h)
	if h.copies != before {
		t.Fatal("rounded layout shift reused stale pixels")
	}
}

func TestCachedScrollLayoutMatchesNestedFullLayout(t *testing.T) {
	for _, scale := range []float32{1, 1.25, 2, 3} {
		for _, supported := range []bool{false, true} {
			t.Run(fmt.Sprint(scale, supported), func(t *testing.T) {
				content := Column().Gap(7.25).Padding(2.5, 3.25)
				var nested *Element
				for i := range 12 {
					left := Column(Text(fmt.Sprint("Title ", i)).Height(22), Button("Action", nil).Height(28)).Gap(3.5).Padding(.25).Grow(1)
					grid := Grid(2, Text("A").Height(14), Text("B").Height(17), Text("C").Height(19), Text("Hidden").Hidden(i%2 == 0)).Gap(2.5).Width(120)
					clipped := Box(Column(Text("Clipped").Height(90))).Size(70, 35).Padding(1.25).Clip()
					content.Append(Row(left, grid, clipped).AlignItems([]Align{Start, Center, End, Stretch}[i%4]).Gap(4.25).Padding(.5))
					if i == 2 {
						nested = ScrollView(Column(Text("First").Height(24), Text("Second").Height(25), Text("Third").Height(26))).Height(35).Padding(1.5).Background(RGB(220, 230, 240))
						content.Append(nested)
					}
				}
				scroller := ScrollView(content).Fill().Background(RGB(240, 245, 250))
				h := newScrollScreen(View(scroller), scale, supported)
				defer h.Close()
				h.Document.live.scrollRows(nested, 7.5)
				h.Step()
				checkScrollPixels(t, h)
				for _, dy := range []float32{8, 8, 17, -11, .25, 31, -7, 100, -100} {
					h.Document.live.scrollRows(scroller, max(0, min(scroller.maxScroll(), scroller.scroll+dy)))
					h.Step()
					checkScrollPixels(t, h)
				}
				if supported && powerOfTwo(scale) && h.copies == 0 {
					t.Fatal("cached layout never exercised scroll copy")
				}
			})
		}
	}
}

func TestCleanScrollViewReusesFrameStorage(t *testing.T) {
	content := Column().Gap(0)
	for range 100 {
		content.Append(Text("Retained row").Height(24))
	}
	scroller := ScrollView(content).Fill()
	view := NewTester(scroller, 480, 320)
	defer view.Close()
	step := func() {
		view.Document.live.scrollRows(scroller, 8)
		view.Step()
		view.Document.live.scrollRows(scroller, 0)
		view.Step()
	}
	step()
	before := view.Document.Stats().Frames
	if n := testing.AllocsPerRun(30, step); n != 0 {
		t.Fatalf("clean scroll allocated %v times", n)
	}
	if view.Document.Stats().Frames-before < 60 {
		t.Fatal("allocation check did not exercise repeated frames")
	}
}

type regionScreen struct {
	*scrollScreen
	bandCapacity int
	regions      int
}

func (h *regionScreen) RetainsPixels() bool { return true }
func (h *regionScreen) PresentRegion(img *image.RGBA) {
	h.bandCapacity = cap(img.Pix)
	if h.screen == nil || h.screen.Rect != image.Rect(0, 0, h.Width, h.Height) {
		h.screen = image.NewRGBA(image.Rect(0, 0, h.Width, h.Height))
	}
	if !img.Rect.In(h.screen.Rect) || len(img.Pix) > regionBandBytes {
		panic(fmt.Sprint("region outside window or band too large: ", img.Rect))
	}
	draw.Draw(h.screen, img.Rect, img, img.Rect.Min, draw.Src)
	h.regions++
	h.uploaded += img.Rect.Dx() * img.Rect.Dy()
}
func (h *regionScreen) Present(*image.RGBA, []image.Rectangle) {
	panic("retained window received a full-surface present")
}

func checkRegionPixels(t *testing.T, h *regionScreen) {
	t.Helper()
	v := h.Document.live
	if v.img != nil {
		t.Fatal("retained window kept a full-window surface")
	}
	want := image.NewRGBA(v.size)
	v.paintRegion(want, v.size)
	if !bytes.Equal(h.screen.Pix, want.Pix) {
		for i := 0; i < len(want.Pix); i += 4 {
			if !bytes.Equal(h.screen.Pix[i:i+4], want.Pix[i:i+4]) {
				t.Fatalf("region screen differs at %d,%d", i/4%v.size.Dx(), i/4/v.size.Dx())
			}
		}
	}
}

func TestRegionPresentMatchesFullRepaint(t *testing.T) {
	for _, scale := range []float32{1, 1.25, 2} {
		for _, native := range []bool{false, true} {
			t.Run(fmt.Sprint(scale, native), func(t *testing.T) {
				rows := List(1000, func(i int) string { return fmt.Sprintf("Row %d 中文", i) }).Height(220).SetSelected(2)
				content := Column().Gap(3)
				for i := range 40 {
					content.Append(Text(fmt.Sprintf("Item %d", i)).Height(28).Background(RGB(230, uint8(i*5), 200)))
				}
				input := TextInput("edit me")
				doc := View(Column(Row(input, Button("Go", nil)), rows, ScrollView(content).Height(160).Background(RGB(250, 250, 250))).Padding(7))
				h := &regionScreen{scrollScreen: &scrollScreen{Tester: &Tester{Document: doc, Width: 640, Height: 700, Scale: scale}, supported: native}}
				doc.Mount(h)
				h.Step()
				h.Document.live.frame(false)
				checkRegionPixels(t, h)
				for _, dy := range []float32{8, 8, 48, -16, 1, -9, 700, -700, .25, 8} {
					h.Send(fego.Event{Kind: fego.Scroll, X: 60 * scale, Y: 120 * scale, DY: dy * scale})
					checkRegionPixels(t, h)
					h.Send(fego.Event{Kind: fego.Scroll, X: 60 * scale, Y: 400 * scale, DY: dy * scale})
					checkRegionPixels(t, h)
				}
				if native && h.copies == 0 {
					t.Fatal("native copy path never used")
				}
				h.Click(30, 25)
				h.Type("中文 text")
				checkRegionPixels(t, h)
				doc.ShowToast("saved")
				h.Step()
				checkRegionPixels(t, h)
				doc.ShowDialog(Dialog("modal", Text("content")))
				h.Step()
				checkRegionPixels(t, h)
				doc.CloseDialog()
				h.Step()
				checkRegionPixels(t, h)
				// A window that lost pixels asks for Paint; everything is repainted.
				clear(h.screen.Pix)
				before := h.regions
				h.Send(fego.Event{Kind: fego.Paint})
				checkRegionPixels(t, h)
				if h.regions-before < 2 && scale > 1 {
					t.Fatal("full repaint was not split into bounded bands")
				}
				// A Paint carrying the lost area repaints only that area.
				doc.ShowToast("")
				h.Step()
				lost := image.Rect(37, 91, 245, 133)
				draw.Draw(h.screen, lost, image.Black, image.Point{}, draw.Src)
				h.uploaded = 0
				h.Send(fego.Event{Kind: fego.Paint, X: float32(lost.Min.X), Y: float32(lost.Min.Y), Width: lost.Dx(), Height: lost.Dy()})
				checkRegionPixels(t, h)
				if h.uploaded != lost.Dx()*lost.Dy() {
					t.Fatal("exposure repainted", h.uploaded, "pixels")
				}
				// An exposure before a queued scroll is presented cannot reuse copied pixels.
				draw.Draw(h.screen, lost, image.Black, image.Point{}, draw.Src)
				h.Document.live.input(fego.Event{Kind: fego.Scroll, X: 60 * scale, Y: 120 * scale, DY: 8 * scale})
				if native && h.Document.live.scrolling == nil {
					t.Fatal("queued scroll did not plan a pixel copy")
				}
				h.Send(fego.Event{Kind: fego.Paint, X: float32(lost.Min.X), Y: float32(lost.Min.Y), Width: lost.Dx(), Height: lost.Dy()})
				checkRegionPixels(t, h)
			})
		}
	}
}

func TestRegionBandReleasedAfterLargeFrames(t *testing.T) {
	rows := List(1000, func(i int) string { return fmt.Sprint("Row ", i) }).Fill()
	doc := View(rows)
	h := &regionScreen{scrollScreen: &scrollScreen{Tester: &Tester{Document: doc, Width: 640, Height: 460, Scale: 1}, supported: true}}
	doc.Mount(h)
	h.Step()
	v := h.Document.live
	v.frame(false)
	if cap(v.bandMem) <= smallBandBytes || v.bandTimer == nil {
		t.Fatal("full repaint did not keep a large band under an idle timer", cap(v.bandMem))
	}
	v.trimBand()
	if v.bandMem != nil {
		t.Fatal("idle trim kept the large band")
	}
	h.Send(fego.Event{Kind: fego.Paint})
	h.Send(fego.Event{Kind: fego.Scroll, X: 20, Y: 50, DY: 8})
	if cap(v.bandMem) > smallBandBytes {
		t.Fatal("a frame of small strips kept the large band", cap(v.bandMem))
	}
	h.Send(fego.Event{Kind: fego.Scroll, X: 20, Y: 50, DY: 8})
	if cap(v.bandMem) == 0 || cap(v.bandMem) > smallBandBytes {
		t.Fatal("small strips did not reuse a small band", cap(v.bandMem))
	}
	checkRegionPixels(t, h)
	h.Close()
	if v.bandMem != nil {
		t.Fatal("closed view kept its band")
	}
}

func TestChartUpdatesMatchFullRepaint(t *testing.T) {
	for _, makeChart := range []func(...Series) *Chart{LineChart, BarChart, AreaChart, StackedBarChart} {
		for _, scale := range []float32{.75, 1, 1.25, 2} {
			c := makeChart(Series{Name: "First", Values: []float64{3, -1, 2, 5}})
			h := newScrollScreen(View(Column(c.Element.Fill()).Padding(9)), scale, true)
			for i, s := range []Series{
				{Name: "First", Values: []float64{9, math.NaN(), -4, 8}},
				{Name: "Second", Color: RGB(81, 22, 89), Values: []float64{-4, 2, 9, 0}},
				{Name: "Second"}, {Name: "Second", Values: []float64{1, 3, 2}},
			} {
				h.uploaded = 0
				c.SetSeries(s)
				h.Step()
				if i == 0 && (h.uploaded == 0 || h.uploaded >= c.rect.pixels(scale).Dx()*c.rect.pixels(scale).Dy()) {
					t.Fatalf("unchanged chart chrome repainted at scale %v: %d pixels", scale, h.uploaded)
				}
				checkScrollPixels(t, h)
			}
			c.selectSample(1)
			c.SetSeries(Series{Name: "Second", Values: []float64{-30, 20, 15}})
			h.Step()
			checkScrollPixels(t, h)
			h.Close()
		}
	}
}

func TestUnfocusedInputSuffixDamageMatchesFullRepaint(t *testing.T) {
	for _, scale := range []float32{.75, 1, 1.25, 2} {
		field := TextInput("Workspace 1231").Width(280).FloatingLabel("工作区")
		h := newScrollScreen(View(Column(field).Padding(13)), scale, true)
		v := h.Document.live
		inner := v.inputInner(field).pixels(scale)
		field.SetText("Workspace 1232")
		if len(v.dirty) != 1 || v.dirty[0].Min.X <= inner.Min.X {
			t.Fatalf("unchanged prefix included at scale %v: %v", scale, v.dirty)
		}
		h.Step()
		checkScrollPixels(t, h)
		for _, text := range []string{"Workspace 12j", "Workspace 12中文", "", "Workspace", "Workspace 1"} {
			field.SetText(text)
			h.Step()
			checkScrollPixels(t, h)
		}
		h.Key("Tab", false, false)
		field.SetText("Workspace 2")
		h.Step()
		checkScrollPixels(t, h)
		h.Close()
	}
}

func TestFloatingSelectDamagesShortValues(t *testing.T) {
	field := Select([]string{"AB", "BA"}, 0).Width(390).FloatingLabel("Title")
	h := newScrollScreen(View(Column(field).Padding(12)), 1.25, true)
	defer h.Close()
	for _, i := range []int{1, -1, 0, 1} {
		field.SetSelected(i)
		h.Step()
		if i == 1 {
			for _, r := range h.Damage() {
				if r.Dx() >= 100 {
					t.Fatalf("short selection repainted %v", r)
				}
			}
		}
		checkScrollPixels(t, h)
	}
}

func TestFocusedEditorReusesScrollPixels(t *testing.T) {
	lines := strings.Repeat("var item = 42 // comment 中文\n", 120)
	for _, scale := range []float32{1, 2} {
		editor := CodeEditor(lines).Fill()
		h := newScrollScreen(View(Column(editor).Padding(8)), scale, true)
		h.Click(editor.rect.X+30, editor.rect.Y+20)
		h.Step()
		if h.Document.live.focused != editor {
			t.Fatal("editor did not gain focus")
		}
		h.copies = 0
		for _, dy := range []float32{16, 24, -12, 32} {
			h.Send(fego.Event{Kind: fego.Scroll, X: (editor.rect.X + 20) * scale, Y: (editor.rect.Y + 20) * scale, DY: dy * scale})
			checkScrollPixels(t, h)
		}
		if h.copies == 0 {
			t.Fatalf("focused editor did not reuse scroll pixels at scale %v", scale)
		}
		h.Close()
	}
}

func TestVirtualListScrollCopiesMatchFullLayout(t *testing.T) {
	for _, scale := range []float32{1, 2} {
		for _, leftBar := range []bool{false, true} {
			list := VirtualList(VirtualListOptions{Count: 200, EstimatedHeight: 32, ScrollbarLeft: leftBar, MultiSelect: true}, func(i int) *Element {
				return Text(fmt.Sprintf("Item %d", i)).Height(float32(28 + i%3*8))
			})
			h := newScrollScreen(View(Column(list.Element.Fill()).Padding(8)), scale, true)
			h.copies = 0
			for _, dy := range []float32{12, 24, 16, -20, 40, -12} {
				h.Send(fego.Event{Kind: fego.Scroll, X: (list.rect.X + 40) * scale, Y: (list.rect.Y + 40) * scale, DY: dy * scale})
				checkScrollPixels(t, h)
			}
			if h.copies == 0 {
				t.Fatalf("VirtualList did not reuse scroll pixels at scale %v left=%v", scale, leftBar)
			}
			// Jump to the last row of a height block, then cross the boundary
			// in both directions with measured and unmeasured rows nearby.
			list.ScrollTo(vlistPageSize - 1)
			h.Step()
			checkScrollPixels(t, h)
			for _, dy := range []float32{52, -76} {
				h.Send(fego.Event{Kind: fego.Scroll, X: (list.rect.X + 40) * scale, Y: (list.rect.Y + 40) * scale, DY: dy * scale})
				checkScrollPixels(t, h)
			}
			list.keyDown(fego.Event{Kind: fego.KeyDown, Key: "a", Control: true})
			if !list.allSelected || len(list.SelectedKeys()) != 200 {
				t.Fatalf("Ctrl+A failed: allSelected=%v count=%d", list.allSelected, len(list.SelectedKeys()))
			}
			list.choose(3, false, true)
			if list.isChosen(3) || len(list.SelectedKeys()) != 199 {
				t.Fatal("toggle deselection under allSelected failed")
			}
			h.Close()
		}
	}
}

type flingFrameHost struct {
	*scrollScreen
	frames []func(time.Time)
}

func (f *flingFrameHost) OnFrame(fn func(time.Time)) func() {
	idx := len(f.frames)
	f.frames = append(f.frames, fn)
	return func() { f.frames[idx] = nil }
}

func TestTouchFlingScrollMomentum(t *testing.T) {
	rows := make([]*Element, 200)
	for i := range rows {
		rows[i] = Text(fmt.Sprintf("Row %d", i)).Height(32)
	}
	sv := ScrollView(Column(rows...)).Fill()
	doc := View(sv)
	f := &flingFrameHost{scrollScreen: &scrollScreen{Tester: &Tester{Document: doc, Width: 320, Height: 240, Scale: 1}}}
	doc.Mount(f)
	doc.live.frame(false)
	for i := range 3 {
		if i > 0 {
			time.Sleep(6 * time.Millisecond)
		}
		f.Send(fego.Event{Kind: fego.Scroll, X: 40, Y: 40, DY: 36, ScrollPhase: 1})
	}
	beforeLift := sv.scroll
	f.Send(fego.Event{Kind: fego.Scroll, X: 40, Y: 40, ScrollPhase: 2})
	now := time.Now()
	for step := range 40 {
		now = now.Add(16 * time.Millisecond)
		for _, fn := range f.frames {
			if fn != nil {
				fn(now)
			}
		}
		_ = step
	}
	if sv.scroll <= beforeLift {
		t.Fatalf("fling did not advance scroll after lift: before=%v after=%v", beforeLift, sv.scroll)
	}
	f.Close()
}

func powerOfTwo(scale float32) bool {
	frac, _ := math.Frexp(float64(scale))
	return frac == .5
}
