package ui

import (
	"math"
	"reflect"
	"testing"

	"github.com/zatxm/fego/v26"
)

func TestFormControlsEditing(t *testing.T) {
	var code, money string
	otp := InputOTP(4, func(s string) { code = s })
	decimal := DecimalInput("", 2, func(s string) { money = s })
	var tags []string
	token := TokenField(nil, func(s []string) { tags = s })
	test := NewTester(Column(otp, decimal, token), 320, 280)
	defer test.Close()
	test.Click(10, 10)
	test.Type("12x 345")
	if code != "1234" || otp.Text() != "1234" {
		t.Fatalf("OTP %q text %q", code, otp.Text())
	}
	test.Click(10, 60)
	test.Type("9007199254740993.25")
	if money != "9007199254740993.25" {
		t.Fatalf("rounded monetary value %q", money)
	}
	input := token.children[1].children[0]
	test.Send(fego.Event{Kind: fego.PointerDown, X: 10, Y: 115, Button: 1})
	test.Send(fego.Event{Kind: fego.PointerUp, X: 10, Y: 115, Button: 1})
	test.Type("network")
	test.Key("Enter", false, false)
	if !reflect.DeepEqual(tags, []string{"network"}) || input.Text() != "" {
		t.Fatalf("tags %v input %q", tags, input.Text())
	}
}

func TestVirtualListRetainsVisibleRowsAndSelectsByKey(t *testing.T) {
	calls := 0
	var selected []int
	var activation int
	list := VirtualList(VirtualListOptions{Count: 100000, Key: func(i int) int { return i + 100 }, Headers: []int{0, 10, 30}, MultiSelect: true}, func(i int) *Element {
		calls++
		if i%2 == 0 {
			return Text("Tall").Height(48)
		}
		return Button("Short", func() { activation = i }).Height(24)
	}).OnSelection(func(keys []int) { selected = keys })
	test := NewTester(list.Element, 320, 240)
	defer test.Close()
	if calls < 4 || calls > 20 {
		t.Fatalf("built %d initial rows", calls)
	}
	test.Click(18, 60)
	if activation != 1 {
		t.Fatalf("virtual child did not receive click: %d", activation)
	}
	initial := list.rows[4]
	test.Send(fego.Event{Kind: fego.Scroll, X: 300, Y: 160, DY: 30})
	if list.rows[4] != initial {
		t.Fatal("visible row was replaced across scrolling")
	}
	if initial.widget != &noWidget {
		t.Fatal("row wrapper allocated an independent widget state")
	}
	initial.children[0].Height(88)
	test.Send(fego.Event{Kind: fego.Scroll, X: 300, Y: 160, DY: 1})
	if initial.measuredHeight != 88 || list.top(5)-list.top(4) != 88 {
		t.Fatal("pending layout reused a stale row height while scrolling")
	}
	list.ScrollTo(14)
	test.Step()
	if a, b := list.Visible(); a != 14 || b < 16 {
		t.Fatalf("noticeable scroll jump: visible %d..%d", a, b)
	}
	header := list.rows[10]
	if header == nil || header.rect.Y != 0 {
		t.Fatal("section header not pinned")
	}
	test.Document.live.focus(list.Element)
	test.Key("Home", false, false)
	test.Key("ArrowDown", true, false)
	if !reflect.DeepEqual(selected, []int{101, 102}) {
		t.Fatalf("range selection %v", selected)
	}
	list.ScrollTo(90000)
	test.Step()
	if len(list.rows) > 25 || calls > 55 {
		t.Fatalf("built %d and retained %d rows", calls, len(list.rows))
	}
}

func TestVirtualListHeightBlocks(t *testing.T) {
	const n = 5*vlistPageSize + 7
	const estimate = 34.5
	list := VirtualList(VirtualListOptions{Count: n, EstimatedHeight: estimate}, func(int) *Element { return Text("Row") })
	var heights [n]float32
	for i := range heights {
		heights[i] = estimate
	}
	check := func() {
		t.Helper()
		var y float64
		for i := 0; i <= list.options.Count; i++ {
			if got := list.top(i); got != y || list.index(float32(y)) != i {
				t.Fatalf("row %d at %g: top=%g index=%d", i, y, got, list.index(float32(y)))
			}
			if i > 0 && list.index(math.Nextafter32(float32(y), 0)) != i-1 {
				t.Fatalf("row %d starts too early", i)
			}
			if i < list.options.Count {
				y += float64(heights[i])
			}
		}
	}
	for i := n - 1; i >= 0; i-- {
		// Include an unmeasured block and a pair of cancelling deltas.
		if i/vlistPageSize == 1 {
			continue
		}
		heights[i] += float32(i%2)*5 - 2.5
		list.measure(i, heights[i])
	}
	check()
	list.RefreshFrom(3*vlistPageSize + 1)
	for i := 3*vlistPageSize + 1; i < n; i++ {
		heights[i] = estimate
	}
	check()
	list.SetCount(vlistPageSize-1, false)
	check()
	list.SetCount(n, false)
	for i := vlistPageSize - 1; i < n; i++ {
		heights[i] = estimate
	}
	check()
	for i := range heights {
		list.measure(i, estimate)
	}
	if list.heightCount != 0 || list.heightPages != nil || list.sumPages != nil {
		t.Fatal("empty height index still holds memory")
	}
}

func TestVirtualListSparseHeightGrowth(t *testing.T) {
	list := VirtualList(VirtualListOptions{Count: 1}, func(int) *Element { return Text("Row") })
	list.measure(0, 17.25)
	list.SetCount(math.MaxInt32-1, false)
	last := list.options.Count - 1
	list.measure(last, 42.5)
	want := float64(last-1)*36 + 17.25 + 42.5
	if list.top(last+1) != want || len(list.heightPages) != 2 {
		t.Fatal("sparse measurements did not survive growth")
	}
	list.RefreshFrom(1)
	if list.top(last+1) != float64(last)*36+17.25 || len(list.heightPages) != 1 {
		t.Fatal("stale measurement after discarding the tail")
	}
}

func TestVirtualListCompactsMeasurementsAfterShrink(t *testing.T) {
	const retained = 24
	headers := make([]int, 128)
	for i := range headers {
		headers[i] = i * 4
	}
	list := VirtualList(VirtualListOptions{Count: 1024, EstimatedHeight: 36, MultiSelect: true, Headers: headers}, func(int) *Element {
		return Text("Row")
	})
	keys := make([]int, 1024)
	for i := range keys {
		keys[i] = i
		list.measure(i, 32+float32(i%7)/4)
	}
	list.SetSelectedKeys(keys...)
	var offsets [retained + 1]float64
	for i := range offsets {
		offsets[i] = list.top(i)
	}
	list.SetCount(retained, false)
	if list.heightCount != retained || len(list.chosen) != retained || cap(list.options.Headers) > 8 {
		t.Fatal("shrinking the collection did not compact retained state")
	}
	for i, offset := range offsets {
		if list.top(i) != offset || list.index(float32(offset)) != i {
			t.Fatalf("row %d moved or lost its measured height", i)
		}
	}
	list.SetCount(0, false)
	if list.heightPages != nil || list.sumPages != nil || list.heightCount != 0 || list.allSelected || list.options.Headers != nil || list.chosen != nil {
		t.Fatal("empty list retained its measurements, headers or index selections")
	}
}

func TestVirtualListFollowsAppendAndReorders(t *testing.T) {
	var dragged []int
	var before int
	list := VirtualList(VirtualListOptions{
		Count: 100000,
		Reorder: func(rows []int, destination int) {
			dragged, before = rows, destination
		},
	}, func(i int) *Element {
		return Text("Row").Height(float32(30 + i%3*12))
	})
	test := NewTester(list.Element, 260, 190)
	defer test.Close()
	test.Send(fego.Event{Kind: fego.PointerDown, X: 40, Y: 10, Button: 1})
	test.Send(fego.Event{Kind: fego.PointerUp, X: 40, Y: 65, Button: 1})
	if !reflect.DeepEqual(dragged, []int{0}) || before != 2 {
		t.Fatalf("drag moved %v before %d", dragged, before)
	}
	list.ScrollToEnd()
	test.Step()
	_, last := list.Visible()
	if last != 99999 || !list.AtEnd() {
		t.Fatalf("last visual row %d, at end %t", last, list.AtEnd())
	}
	lastRow := list.rows[last]
	list.SetCount(100001, true)
	test.Step()
	_, last = list.Visible()
	if last != 100000 || list.rows[99999] != lastRow {
		t.Fatalf("append lost the tail at row %d", last)
	}
}

func TestCommandPaletteRunsKeyboardMatch(t *testing.T) {
	root := Column()
	doc := View(root)
	ran := false
	root.Append(CommandPalette(doc, "Actions", Command{
		Label: "Open files", Keywords: "Settings", Action: func() { t.Error("ran the first result instead of the highlighted one") },
	}, Command{
		Label: "Open preferences", Keywords: "Settings", Action: func() { ran = true },
	}))
	test := NewDocumentTester(doc, 480, 320)
	defer test.Close()
	test.Click(10, 10)
	test.Type("missing")
	test.Key("Enter", false, false)
	if doc.live.dialog == nil {
		t.Fatal("empty search results closed the palette")
	}
	test.Key("a", false, true)
	test.Type("settings")
	test.Key("ArrowDown", false, false)
	test.Key("Enter", false, false)
	if !ran || doc.live.dialog != nil {
		t.Fatal("keyboard did not invoke and dismiss the palette")
	}
}
