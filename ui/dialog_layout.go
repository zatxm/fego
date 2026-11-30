package ui

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

type wrappedLabel struct {
	source, lines string
	width, size   float32
	bold          bool
}

func (v *view) labelText(e *Element) string {
	if wrapped, ok := v.dialogLines[e]; ok {
		return wrapped
	}
	if wrap := e.wrap; wrap != nil && wrap.width > 0 && wrap.source == e.text {
		return wrap.lines
	}
	return e.text
}

func (v *view) reflowLabel(e *Element, width float32) {
	w := e.wrap
	size := v.font(e)
	if width <= 0 || w.width == width && w.size == size && w.bold == e.style.bold && w.source == e.text {
		return
	}
	previous := v.labelText(e)
	// Streaming labels only need the last visual line laid out again. The
	// prefix before it ends at an existing hard or soft line break.
	if w.width == width && w.size == size && w.bold == e.style.bold && strings.HasPrefix(e.text, w.source) {
		start := strings.LastIndexByte(w.lines, '\n') + 1
		tail := len(w.lines) - start
		w.lines = w.lines[:start] + v.wrapLabel(e.text[len(w.source)-tail:], width, size, w.bold)
	} else {
		w.lines = v.wrapLabel(e.text, width, size, e.style.bold)
	}
	w.width, w.size, w.bold, w.source = width, size, e.style.bold, e.text
	if w.lines != previous {
		v.reflowed = true
	}
}

func (v *view) fitDialog(bounds, screen Rect) Rect {
	panel := v.dialog
	if len(panel.children) < 2 {
		return bounds
	}
	header, body := panel.children[0], panel.children[1]
	clear(v.dialogLines)
	body.scrollable, body.style.h = false, 0
	width := max(1, bounds.W-panel.style.padding[1]-panel.style.padding[3])
	if len(panel.children) == 3 {
		bar := panel.children[2]
		bar.style.dir = horizontal
		if natural, _ := v.measure(bar); natural > width {
			var widest float32
			for _, action := range bar.children {
				w, _ := v.measure(action)
				widest = max(widest, w)
			}
			bar.style.dir = grid
			bar.style.columns = max(1, int((width+bar.style.gap)/(widest+bar.style.gap)))
		}
	}
	// Lay out once for the actual widths allocated to nested labels, including
	// growing columns and the title beside its close button.
	v.layout(panel, bounds, screen)
	v.wrapDialogLabels(panel, bounds.X+bounds.W-panel.style.padding[1])
	_, natural := v.measure(panel)
	bounds.H = min(natural, max(0, screen.H-32))
	bounds.Y = (screen.H - bounds.H) / 2
	_, titleH := v.measure(header)
	available := bounds.H - panel.style.padding[0] - panel.style.padding[2] - panel.style.gap - titleH
	if len(panel.children) == 3 {
		_, actionsH := v.measure(panel.children[2])
		available -= panel.style.gap + actionsH
	}
	if _, h := v.measure(body); body.growth(false) == 0 && h > available {
		body.scrollable, body.style.h = true, max(1, available)
	} else {
		body.scroll = 0
	}
	return bounds
}

func (v *view) wrapDialogLabels(e *Element, right float32) {
	if e.hidden {
		return
	}
	right = min(right, e.rect.X+e.rect.W)
	if e.kind == kText {
		w := max(1, right-e.rect.X)
		font := v.font(e)
		if natural, _ := v.text.Measure(e.text, font, e.style.bold); natural > w {
			if v.dialogLines == nil {
				v.dialogLines = make(map[*Element]string)
			}
			v.dialogLines[e] = v.wrapLabel(e.text, w, font, e.style.bold)
		}
		return
	}
	for _, child := range e.children {
		v.wrapDialogLabels(child, right-e.style.padding[1])
	}
}

func (v *view) wrapLabel(text string, width, font float32, bold bool) string {
	var out strings.Builder
	first := true
	for line := range strings.SplitSeq(text, "\n") {
		if !first {
			out.WriteByte('\n')
		}
		first = false
		for len(line) > 0 {
			end := v.fittingPrefix(line, width, font, bold)
			if end == 0 {
				_, end = utf8.DecodeRuneInString(line)
			}
			if end < len(line) {
				if ws := strings.LastIndexFunc(line[:end], unicode.IsSpace); ws >= 0 {
					_, n := utf8.DecodeRuneInString(line[ws:])
					end = ws + n
				}
			}
			out.WriteString(line[:end])
			line = line[end:]
			if len(line) > 0 {
				out.WriteByte('\n')
			}
		}
	}
	return out.String()
}
