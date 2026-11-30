package ui

import (
	"testing"

	"github.com/zatxm/fego/v26"
)

func TestPointerCursorTracksReplacedAndDisabledActions(t *testing.T) {
	btn := Button("action", nil).Size(80, 32)
	calls := 0
	row := Box(btn).OnClick(func() { calls++ })
	host := NewTester(row, 240, 150)
	defer host.Close()
	v := host.Document.live
	move := func(x, y float32) { host.Send(fego.Event{Kind: fego.PointerMove, X: x, Y: y}) }
	check := func(want string) {
		t.Helper()
		host.Step()
		if v.pointerCursor != want {
			t.Fatalf("cursor %q, want %q", v.pointerCursor, want)
		}
	}
	b := btn.Bounds()
	x, y := b.X+3, b.Y+8
	move(x, y)
	check("pointer")
	btn.Disabled(true)
	check("default")
	host.Click(x, y)
	if calls != 0 {
		t.Fatal("disabled child activated its parent")
	}
	btn.Disabled(false)
	check("pointer")
	field := TextInput("").Size(80, 32)
	row.Children(field)
	check("text")
	host.Document.ContextMenu(field, x, y, MenuItem{Label: "action", Action: func() {}}, MenuItem{Label: "unavailable", Disabled: true})
	host.Step()
	a := v.popup.row(0)
	move(a.X+6, a.Y+6)
	check("pointer")
	a = v.popup.row(1)
	move(a.X+6, a.Y+6)
	check("default")
	v.closePopup()
	move(x, y)
	check("text")
}
func TestSavedValuePlaceholder(t *testing.T) {
	field := TextInput("").Password(true).FloatingLabel("Key").Placeholder("••••••••").PersistentPlaceholder(true)
	host := NewTester(field, 300, 64)
	defer host.Close()
	if !host.Document.live.showsFieldHint(field) || field.Text() != "" {
		t.Fatal("saved hint should appear without becoming an input value")
	}
}

func TestVirtualListActionCursors(t *testing.T) {
	list := VirtualList(VirtualListOptions{Count: 2, EstimatedHeight: 32, Selectable: func(i int) bool { return i == 1 }}, func(i int) *Element {
		return Row(Text("row"), Button("action", func() {}).Size(54, 32)).FillWidth().Height(32)
	})
	host := NewTester(list.Element.Fill(), 320, 200)
	defer host.Close()
	for _, tc := range []struct {
		x, y   float32
		cursor string
	}{{280, 160, "default"}, {280, 15, "default"}, {280, 47, "pointer"}} {
		host.Send(fego.Event{Kind: fego.PointerMove, X: tc.x, Y: tc.y})
		if got := host.Document.live.pointerCursor; got != tc.cursor {
			t.Fatalf("at %v got %q", tc, got)
		}
	}
}
