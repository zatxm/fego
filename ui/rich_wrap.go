package ui

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Runs borrow the source span's text. Layout is shared by measurement, painting
// and link hit testing, and only rebuilt when the width or font changes.
type richRun struct {
	rect Rect
	span int
	text string
}
type richWrap struct {
	width, font, height float32
	bold                bool
	runs                []richRun
}

func (v *view) reflowRich(e *Element, width float32) {
	layout, size := e.richWrap, v.font(e)
	if width <= 0 || layout.width == width && layout.font == size && layout.bold == e.style.has(styleBold) {
		return
	}
	lineHeight := v.text.LineHeight(size, e.style.has(styleBold))
	for _, span := range e.spans {
		if span.Bold {
			lineHeight = max(lineHeight, v.text.LineHeight(size, true))
			break
		}
	}
	layout.runs = layout.runs[:0]
	var x, y float32
	for i, span := range e.spans {
		bold := span.Bold || e.style.has(styleBold)
		for text := span.Text; len(text) > 0; {
			n := v.fittingPrefix(text, width-x, size, bold)
			if n < len(text) {
				if space := strings.LastIndexFunc(text[:n], unicode.IsSpace); space >= 0 {
					_, count := utf8.DecodeRuneInString(text[space:])
					n = space + count
				} else if x > 0 {
					x = 0
					y += lineHeight
					continue
				} else if n == 0 {
					_, n = utf8.DecodeRuneInString(text)
				}
			}
			w, _ := v.text.Measure(text[:n], size, bold)
			layout.runs = append(layout.runs, richRun{Rect{x, y, w, lineHeight}, i, text[:n]})
			x += w
			text = text[n:]
			if len(text) > 0 {
				x = 0
				y += lineHeight
			}
		}
	}
	height := y + lineHeight
	if height != layout.height {
		v.reflowed = true
	}
	layout.width, layout.font, layout.bold, layout.height = width, size, e.style.has(styleBold), height
}

func (v *view) fittingPrefix(text string, width, size float32, bold bool) int {
	return v.text.FitWidth(text, size, bold, width)
}

func (w *richWrap) firstAt(y float32) int {
	return sort.Search(len(w.runs), func(i int) bool { r := w.runs[i].rect; return r.Y+r.H > y })
}
