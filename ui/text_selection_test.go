package ui

import (
	"bytes"
	"strings"
	"testing"

	"github.com/zatxm/fego/v26"
)

func TestSelectableMarkdownCopiesAcrossBlocks(t *testing.T) {
	const source = "**Hello**, 世界\n\n第二段还有内容"
	message := WrappedMarkdown(source, nil).SelectableText().FillWidth()
	tester := NewTester(Column(message).Fill(), 180, 180)
	defer tester.Close()
	view := tester.Document.live
	start := message.children[0].rect
	finish := message.children[2].rect
	w, _ := view.text.Measure("第二", view.font(message.children[2]), false)
	before := tester.Snapshot()
	tester.Send(fego.Event{Kind: fego.PointerDown, Button: 1, X: start.X + 1, Y: start.Y + 4})
	tester.Send(fego.Event{Kind: fego.PointerMove, X: finish.X + w, Y: finish.Y + 4})
	tester.Send(fego.Event{Kind: fego.PointerUp, Button: 1, X: finish.X + w, Y: finish.Y + 4})
	if bytes.Equal(before.Pix, tester.Snapshot().Pix) {
		t.Fatal("dragging did not paint the selection")
	}
	tester.Send(fego.Event{Kind: fego.KeyDown, Key: "c", Control: true})
	if got := tester.Clipboard(); got != "Hello, 世界\n第二" {
		t.Fatalf("copied text = %q", got)
	}
	tester.Send(fego.Event{Kind: fego.KeyDown, Key: "a", Super: true})
	tester.Send(fego.Event{Kind: fego.KeyDown, Key: "c", Super: true})
	if got := tester.Clipboard(); got != "Hello, 世界\n第二段还有内容" {
		t.Fatalf("copied full message = %q", got)
	}
}

func TestSelectableLabelWrapDoesNotChangeClipboardOrScroll(t *testing.T) {
	const source = "原始换行\n" + "长段落 with mixed text and no artificial line breaks. "
	repeated := strings.Repeat(source, 20)
	label := WrappedText(repeated).SelectableText()
	scroll := ScrollView(label).Fill()
	tester := NewTester(scroll, 210, 95)
	defer tester.Close()
	tester.Send(fego.Event{Kind: fego.Scroll, X: 36, Y: 30, DY: 140})
	before := scroll.scroll
	if before == 0 {
		t.Fatal("fixture did not scroll")
	}
	tester.Click(22, 32)
	if scroll.scroll != before {
		t.Fatal("selecting a scrolled label moved the viewport")
	}
	tester.Send(fego.Event{Kind: fego.KeyDown, Key: "a", Control: true})
	tester.Send(fego.Event{Kind: fego.KeyDown, Key: "c", Control: true})
	if got := tester.Clipboard(); got != repeated {
		t.Fatal("wrapped label introduced additional line breaks")
	}
}

func TestDoubleClickSelectsOnlySingleLineInput(t *testing.T) {
	const value = "输入 framework"
	for _, test := range []struct {
		name  string
		field *Element
		all   bool
	}{
		{"input", TextInput(value).FillWidth(), true},
		{"multiline", TextArea(value).FillWidth(), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			clicks := 0
			test.field.OnClick(func() { clicks++ })
			tester := NewTester(Column(test.field).Fill(), 230, 160)
			defer tester.Close()
			x, y := test.field.rect.X+16, test.field.rect.Y+12
			tester.Click(x, y)
			if test.field.anchor != test.field.cursor {
				t.Fatal("one click unexpectedly selected text")
			}
			tester.Click(x, y)
			if clicks != 2 {
				t.Fatalf("received %d click callbacks, want 2", clicks)
			}
			tester.Send(fego.Event{Kind: fego.KeyDown, Key: "c", Control: true})
			if got := tester.Clipboard(); (got == value) != test.all {
				t.Fatalf("double-click copied %q", got)
			}
		})
	}
}
