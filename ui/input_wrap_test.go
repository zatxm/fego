package ui

import (
	"strings"
	"testing"

	"github.com/zatxm/fego/v26"
)

func TestWrappedTextAreaKeepsSourceAndReflows(t *testing.T) {
	source := strings.Repeat("部署记录 with some English text ", 8) + "\n最后一行"
	field := WrappedTextArea(source).Fill().Bold()
	tt := NewTester(field, 260, 130)
	defer tt.Close()
	v := tt.Document.live
	font := v.font(field)
	inner := v.inputInner(field)
	lines := v.inputVisualLines(field, inner.W, font)
	count := len(lines)
	if count < 3 || field.maxScroll() == 0 || field.Text() != source {
		t.Fatal("long text did not wrap while preserving the source")
	}
	line := lines[1]
	field.own().cursor = line.rune
	x, y := v.caretPosition(field, inner)
	if got := v.textPosition(field, x, y+2); got != line.rune {
		t.Fatalf("hit on wrapped row = %d, want %d", got, line.rune)
	}
	v.focus(field)
	tt.Send(fego.Event{Kind: fego.KeyDown, Key: "a", Control: true})
	tt.Send(fego.Event{Kind: fego.KeyDown, Key: "c", Control: true})
	if tt.Clipboard() != source {
		t.Fatal("copy inserted a hard break into the wrapped source")
	}
	if got := len(v.inputVisualLines(field, inner.W+240, font)); got >= count {
		t.Fatal("a larger width did not reduce the number of visual rows")
	}
}

func TestVirtualListLeftScrollbarWithEditor(t *testing.T) {
	list := VirtualList(VirtualListOptions{Count: 30, EstimatedHeight: 64, ScrollbarLeft: true}, func(int) *Element {
		return WrappedTextArea("A line").Height(64).FillWidth()
	})
	tt := NewTester(list.Element.Fill(), 330, 230)
	defer tt.Close()
	track, _ := scrollbar(list.Element)
	if track.X != list.rect.X || list.rows[0].rect.X < track.X+track.W {
		t.Fatal("the left scrollbar overlaps the editor")
	}
	tt.Send(fego.Event{Kind: fego.Scroll, X: track.X + 100, Y: 20, DY: 180})
	if list.scroll == 0 {
		t.Fatal("scrolling over a short editor did not scroll the list")
	}
	tt.Send(fego.Event{Kind: fego.PointerDown, Button: 1, X: track.X + 5, Y: track.Y + track.H - 3})
	tt.Send(fego.Event{Kind: fego.PointerUp, Button: 1, X: track.X + 5, Y: track.Y + track.H - 3})
	if list.scroll != list.maxScroll() {
		t.Fatal("clicking the left scrollbar did not scroll to the end")
	}
}

func TestFitTextAreaReportsContentHeightWithoutInternalScroll(t *testing.T) {
	input := FitTextArea(strings.Repeat("换行测试 wrapped text ", 12)).Width(168).Height(48)
	tt := NewTester(Column(input).AlignItems(Start).Fill(), 460, 360)
	defer tt.Close()
	height := input.WrappedContentHeight()
	if height <= input.Bounds().H || input.maxScroll() != 0 {
		t.Fatalf("wanted a growing input with no internal scroll, height=%v scroll=%v", height, input.maxScroll())
	}
	input.Width(360)
	tt.Step()
	if wider := input.WrappedContentHeight(); wider >= height || wider <= input.Bounds().H {
		t.Fatalf("width change should reduce the required height: %v -> %v", height, wider)
	}
}

func TestWrappedTextAreaIncrementalRewrapMatchesFull(t *testing.T) {
	base := "First paragraph with enough words to wrap across multiple visual lines.\n" +
		"Second paragraph 中文 testing UTF-8 wrapping behavior cleanly.\n" +
		"Third final line."
	field := WrappedTextArea(base).Width(200).Height(220)
	tt := NewTester(Column(field), 300, 260)
	defer tt.Close()
	v := tt.Document.live
	font := v.font(field)
	inner := v.inputInner(field)
	_ = v.inputVisualLines(field, inner.W, font)

	variants := []string{
		"First paragraph with enough words to wrap across multiple visual lines.\n" +
			"Second paragraph 中文 UPDATED UTF-8 wrapping behavior cleanly.\n" +
			"Third final line.",
		"First paragraph merged with Second paragraph 中文 UPDATED UTF-8 wrapping behavior cleanly.\nThird final line.",
		"Prefix " + base + "\nFourth added paragraph",
		"Short",
		"",
		base,
	}
	for _, txt := range variants {
		field.SetText(txt)
		got := append([]inputVisualLine(nil), v.inputVisualLines(field, inner.W, font)...)
		ref := WrappedTextArea(txt).Width(200).Height(220)
		refView := NewTester(Column(ref), 300, 260)
		want := refView.Document.live.inputVisualLines(ref, refView.Document.live.inputInner(ref).W, font)
		if len(got) != len(want) {
			t.Fatalf("line count mismatch for %q: got=%d want=%d", txt, len(got), len(want))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("line %d mismatch for %q: got=%+v want=%+v", i, txt, got[i], want[i])
			}
		}
		refView.Close()
	}
}
