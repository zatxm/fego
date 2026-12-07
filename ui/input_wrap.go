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
	lines       []inputVisualLine
}

// WrappedTextArea is a multiline input with visual word wrapping.
// Text, selection and clipboard contents retain their original line breaks.
func WrappedTextArea(s string) *Element {
	e := TextArea(s)
	e.own().inputWrap = &inputWrap{width: -1}
	return e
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
	first := max(0, int(e.scroll/lineH))
	for row := first; row < len(lines); row++ {
		y := inner.Y + float32(row)*lineH - e.scroll
		if y >= inner.Y+inner.H {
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
