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
	if width <= 0 || layout.width == width && layout.font == size && layout.bold == e.style.bold {
		return
	}
	lineHeight := v.text.LineHeight(size, e.style.bold)
	for _, span := range e.spans {
		if span.Bold {
			lineHeight = max(lineHeight, v.text.LineHeight(size, true))
			break
		}
	}
	layout.runs = layout.runs[:0]
	var x, y float32
	for i, span := range e.spans {
		bold := span.Bold || e.style.bold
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
	layout.width, layout.font, layout.bold, layout.height = width, size, e.style.bold, height
}

// Search UTF-8 boundaries starting with a short prefix. Long URLs need only
// the bytes near this line measured, even when the remaining text is large.
func (v *view) fittingPrefix(text string, width, size float32, bold bool) int {
	boundary := func(n int) int {
		for n < len(text) && !utf8.RuneStart(text[n]) {
			n++
		}
		return n
	}
	lo, hi := 0, boundary(min(32, len(text)))
	for {
		w, _ := v.text.Measure(text[:hi], size, bold)
		if w > width {
			break
		}
		if hi == len(text) {
			return hi
		}
		lo, hi = hi, boundary(min(hi*2, len(text)))
	}
	for lo+1 < hi {
		mid := boundary(lo + (hi-lo)/2)
		if mid == hi {
			_, n := utf8.DecodeLastRuneInString(text[:hi])
			mid = hi - n
			if mid <= lo {
				break
			}
		}
		w, _ := v.text.Measure(text[:mid], size, bold)
		if w <= width {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo
}

func (w *richWrap) firstAt(y float32) int {
	return sort.Search(len(w.runs), func(i int) bool { r := w.runs[i].rect; return r.Y+r.H > y })
}
