package ui

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

type inputVisualLine struct {
	start, end int
	rune       int
}

type inputWrap struct {
	text        string
	width, font float32
	bold        bool
	fitContent  bool
	lines       []inputVisualLine
}

// WrappedTextArea is a multiline input with visual word wrapping.
// Text, selection and clipboard contents retain their original line breaks.
func WrappedTextArea(s string) *Element {
	e := TextArea(s)
	e.own().inputWrap = &inputWrap{width: -1}
	return e
}

// FitTextArea wraps text and leaves scrolling to its parent. Use
// WrappedContentHeight after layout to size the input to its content.
func FitTextArea(s string) *Element {
	e := WrappedTextArea(s)
	e.inputWrap.fitContent = true
	return e
}

// WrappedContentHeight reports the fitted height of a mounted wrapped text
// area at its current width, including the text insets.
func (e *Element) WrappedContentHeight() float32 {
	v := e.view
	if v == nil || v.scale <= 0 || e.inputWrap == nil || e.rect.W <= 0 {
		return 0
	}
	font := v.font(e)
	lines := v.inputVisualLines(e, v.inputInner(e).W, font)
	return 20 + float32(len(lines))*v.inputLineHeight(font)
}

func (v *view) inputVisualLines(e *Element, width, font float32) []inputVisualLine {
	w := e.inputWrap
	width = max(0, (width-2)*v.scale)
	font *= v.scale
	if w.text == e.text && w.width == width && w.font == font && w.bold == e.style.bold {
		return w.lines
	}
	w.text, w.width, w.font, w.bold = e.text, width, font, e.style.bold
	w.lines = w.lines[:0]
	start, offset := 0, 0
	for line := range strings.SplitSeq(e.text, "\n") {
		for {
			end := v.fittingPrefix(line, width, font, w.bold)
			if end == 0 && len(line) > 0 {
				_, end = utf8.DecodeRuneInString(line)
			}
			if end < len(line) {
				if next, size := utf8.DecodeRuneInString(line[end:]); unicode.IsSpace(next) {
					end += size
				} else if i := strings.LastIndexFunc(line[:end], unicode.IsSpace); i > 0 {
					_, size := utf8.DecodeRuneInString(line[i:])
					end = i + size
				}
			}
			w.lines = append(w.lines, inputVisualLine{start, start + end, offset})
			offset += utf8.RuneCountInString(line[:end])
			start += end
			line = line[end:]
			if line == "" {
				break
			}
		}
		start++
		offset++
	}
	return w.lines
}

func inputVisualRow(lines []inputVisualLine, cursor int) int {
	return sort.Search(len(lines), func(i int) bool { return lines[i].rune > cursor }) - 1
}

func (v *view) wrappedAdvance(e *Element, s string, font float32) float32 {
	width, _ := v.text.Measure(s, font*v.scale, e.style.bold)
	return width / v.scale
}

func (v *view) paintWrappedInput(p *Painter, e *Element, inner Rect, font float32, ink Color) {
	lines := v.inputVisualLines(e, inner.W, font)
	start, end := min(e.cursor, e.anchor), max(e.cursor, e.anchor)
	lineH := v.inputLineHeight(font)
	clipTop := max(inner.Y, float32(p.clip.Min.Y)/p.scale)
	clipBottom := min(inner.Y+inner.H, float32(p.clip.Max.Y)/p.scale)
	first := max(0, int((clipTop-inner.Y+e.scroll)/lineH))
	for row := first; row < len(lines); row++ {
		y := inner.Y + float32(row)*lineH - e.scroll
		if y >= clipBottom {
			break
		}
		line := lines[row]
		text := e.text[line.start:line.end]
		a, b := max(start, line.rune), min(end, line.rune+utf8.RuneCountInString(text))
		if v.focused == e && a < b {
			x := v.wrappedAdvance(e, text[:runeByteOffset(text, a-line.rune)], font)
			right := v.wrappedAdvance(e, text[:runeByteOffset(text, b-line.rune)], font)
			p.Rect(Rect{inner.X + x, y, right - x, lineH}, mix(v.theme.Surface, v.theme.Accent, .2))
		}
		p.Label(text, inner.X, y, font, ink, e.style.bold)
	}
}
