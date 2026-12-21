package ui

import (
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

type inputVisualLine struct {
	start, end int
	rune       int
}

type inputParagraph struct {
	startByte, endByte int
	startRune, endRune int
	firstLine, endLine int
}

type inputWrap struct {
	text         string
	width, font  float32
	bold         bool
	fitContent   bool
	lines        []inputVisualLine
	paragraphs   []inputParagraph
	scratchLines []inputVisualLine
	scratchParas []inputParagraph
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

func commonPrefixUTF8(a, b string) int {
	n := min(len(a), len(b))
	i := 0
	for i < n && a[i] == b[i] {
		i++
	}
	for i > 0 && ((i < len(a) && !utf8.RuneStart(a[i])) || (i < len(b) && !utf8.RuneStart(b[i]))) {
		i--
	}
	return i
}

func commonSuffixUTF8(a, b string) int {
	n := min(len(a), len(b))
	j := 0
	for j < n && a[len(a)-1-j] == b[len(b)-1-j] {
		j++
	}
	for j > 0 && ((len(a)-j > 0 && !utf8.RuneStart(a[len(a)-j])) || (len(b)-j > 0 && !utf8.RuneStart(b[len(b)-j]))) {
		j--
	}
	return j
}

func (v *view) wrapParagraphText(segment string, startByte, startRune int, width, font float32, bold bool, lines []inputVisualLine, paras []inputParagraph) ([]inputVisualLine, []inputParagraph) {
	pos, offset := startByte, startRune
	for line := range strings.SplitSeq(segment, "\n") {
		pByte, pRune, first := pos, offset, len(lines)
		for {
			end := v.fittingPrefix(line, width, font, bold)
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
			lines = append(lines, inputVisualLine{pos, pos + end, offset})
			offset += utf8.RuneCountInString(line[:end])
			pos += end
			line = line[end:]
			if line == "" {
				break
			}
		}
		paras = append(paras, inputParagraph{pByte, pos, pRune, offset, first, len(lines)})
		pos++
		offset++
	}
	return lines, paras
}

func (v *view) inputVisualLines(e *Element, width, font float32) []inputVisualLine {
	w := e.inputWrap
	width = max(0, (width-2)*v.scale)
	font *= v.scale
	if w.text == e.text && w.width == width && w.font == font && w.bold == e.style.has(styleBold) {
		return w.lines
	}
	oldText := w.text
	sameStyle := w.width == width && w.font == font && w.bold == e.style.has(styleBold)
	w.text, w.width, w.font, w.bold = e.text, width, font, e.style.has(styleBold)
	if sameStyle && len(w.paragraphs) > 0 && oldText != "" && e.text != "" {
		pLen := commonPrefixUTF8(oldText, e.text)
		sLen := commonSuffixUTF8(oldText[pLen:], e.text[pLen:])
		editStart, oldEnd := pLen, len(oldText)-sLen
		p0 := sort.Search(len(w.paragraphs), func(i int) bool { return w.paragraphs[i].endByte >= editStart })
		p1 := sort.Search(len(w.paragraphs), func(i int) bool { return w.paragraphs[i].endByte >= oldEnd })
		if p0 < len(w.paragraphs) && p1 < len(w.paragraphs) {
			byteDelta := len(e.text) - len(oldText)
			segStartByte, segStartRune := w.paragraphs[p0].startByte, w.paragraphs[p0].startRune
			segEndByte := w.paragraphs[p1].endByte + byteDelta
			if segStartByte <= segEndByte && segEndByte <= len(e.text) {
				w.scratchLines, w.scratchParas = v.wrapParagraphText(
					e.text[segStartByte:segEndByte], segStartByte, segStartRune,
					width, font, w.bold, w.scratchLines[:0], w.scratchParas[:0],
				)
				oldFirstLine, oldEndLine := w.paragraphs[p0].firstLine, w.paragraphs[p1].endLine
				mLines, mParas := len(w.scratchLines), len(w.scratchParas)
				lineDelta := mLines - (oldEndLine - oldFirstLine)
				paraDelta := mParas - (p1 + 1 - p0)
				oldMidRunes := w.paragraphs[p1].endRune - w.paragraphs[p0].startRune
				newMidRunes := w.scratchParas[mParas-1].endRune - w.scratchParas[0].startRune
				runeDelta := newMidRunes - oldMidRunes

				for k := oldEndLine; k < len(w.lines); k++ {
					w.lines[k].start += byteDelta
					w.lines[k].end += byteDelta
					w.lines[k].rune += runeDelta
				}
				oldLineCount := len(w.lines)
				if lineDelta > 0 {
					w.lines = append(w.lines, make([]inputVisualLine, lineDelta)...)
					copy(w.lines[oldFirstLine+mLines:], w.lines[oldEndLine:oldLineCount])
				} else if lineDelta < 0 {
					copy(w.lines[oldFirstLine+mLines:], w.lines[oldEndLine:])
					w.lines = w.lines[:oldLineCount+lineDelta]
				}
				copy(w.lines[oldFirstLine:oldFirstLine+mLines], w.scratchLines)

				for k := p1 + 1; k < len(w.paragraphs); k++ {
					w.paragraphs[k].startByte += byteDelta
					w.paragraphs[k].endByte += byteDelta
					w.paragraphs[k].startRune += runeDelta
					w.paragraphs[k].endRune += runeDelta
					w.paragraphs[k].firstLine += lineDelta
					w.paragraphs[k].endLine += lineDelta
				}
				for k := range w.scratchParas {
					w.scratchParas[k].firstLine += oldFirstLine
					w.scratchParas[k].endLine += oldFirstLine
				}
				oldParaCount := len(w.paragraphs)
				if paraDelta > 0 {
					w.paragraphs = append(w.paragraphs, make([]inputParagraph, paraDelta)...)
					copy(w.paragraphs[p0+mParas:], w.paragraphs[p1+1:oldParaCount])
				} else if paraDelta < 0 {
					copy(w.paragraphs[p0+mParas:], w.paragraphs[p1+1:])
					w.paragraphs = w.paragraphs[:oldParaCount+paraDelta]
				}
				copy(w.paragraphs[p0:p0+mParas], w.scratchParas)
				return w.finishWrap()
			}
		}
	}
	w.lines, w.paragraphs = v.wrapParagraphText(e.text, 0, 0, width, font, w.bold, w.lines[:0], w.paragraphs[:0])
	return w.finishWrap()
}

func (w *inputWrap) finishWrap() []inputVisualLine {
	// A large paste can grow both the persistent index and the edit
	// buffers. A full reflow can bypass the edit buffers entirely.
	if cap(w.scratchLines) > max(64, 4*min(len(w.scratchLines), len(w.lines))) {
		w.scratchLines = nil
	}
	if cap(w.scratchParas) > max(64, 4*min(len(w.scratchParas), len(w.paragraphs))) {
		w.scratchParas = nil
	}
	if cap(w.lines) > max(64, 4*len(w.lines)) {
		w.lines = slices.Clone(w.lines)
	}
	if cap(w.paragraphs) > max(64, 4*len(w.paragraphs)) {
		w.paragraphs = slices.Clone(w.paragraphs)
	}
	return w.lines
}

func inputVisualRow(lines []inputVisualLine, cursor int) int {
	return sort.Search(len(lines), func(i int) bool { return lines[i].rune > cursor }) - 1
}

func (v *view) wrappedAdvance(e *Element, s string, font float32) float32 {
	width, _ := v.text.Measure(s, font*v.scale, e.style.has(styleBold))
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
		p.Label(text, inner.X, y, font, ink, e.style.has(styleBold))
	}
}
