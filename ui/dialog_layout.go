package ui

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

type wrappedLabel struct {
	source, lines      string
	width, size, scale float32
	bold               bool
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
	sameLayout := w.width == width && w.size == size && w.scale == v.scale && w.bold == e.style.has(styleBold)
	if width <= 0 || sameLayout && w.source == e.text {
		return
	}
	previous := v.labelText(e)
	// Streaming labels only need the last visual line laid out again. The
	// prefix before it ends at an existing hard or soft line break.
	if sameLayout && strings.HasPrefix(e.text, w.source) {
		start := strings.LastIndexByte(w.lines, '\n') + 1
		tail := len(w.lines) - start
		w.lines = w.lines[:start] + v.wrapLabel(e.text[len(w.source)-tail:], width, size, w.bold)
	} else {
		w.lines = v.wrapLabel(e.text, width, size, e.style.has(styleBold))
	}
	w.width, w.size, w.scale, w.bold, w.source = width, size, v.scale, e.style.has(styleBold), e.text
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
	body.flags &^= flagScrollable
	body.style.h = 0
	v.beginMeasurePass()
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
			bar.style.columns = max(1, int32((width+bar.style.gap)/(widest+bar.style.gap)))
			v.beginMeasurePass()
		}
	}
	// Lay out once for the actual widths allocated to nested labels, including
	// growing columns and the title beside its close button.
	v.layout(panel, bounds, screen)
	v.wrapDialogLabels(panel, bounds.X+bounds.W-panel.style.padding[1])
	v.beginMeasurePass()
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
		body.flags |= flagScrollable
		body.style.h = max(1, available)
		v.beginMeasurePass()
	} else {
		body.scroll = 0
	}
	return bounds
}

func (v *view) wrapDialogLabels(e *Element, right float32) {
	if e.has(flagHidden) {
		return
	}
	right = min(right, e.rect.X+e.rect.W)
	if e.kind == kText && !e.has(flagPlainMarkdown) {
		w := max(1, right-e.rect.X)
		font := v.font(e)
		width, size := v.labelFitMetrics(w, font)
		if natural, _ := v.text.Measure(e.text, size, e.style.has(styleBold)); natural > width {
			if v.dialogLines == nil {
				v.dialogLines = make(map[*Element]string)
			}
			v.dialogLines[e] = v.wrapLabel(e.text, w, font, e.style.has(styleBold))
		}
		return
	}
	for _, child := range e.children {
		v.wrapDialogLabels(child, right-e.style.padding[1])
	}
}

func (v *view) labelFitMetrics(width, font float32) (float32, float32) {
	if v.scale > 0 && v.scale != 1 {
		return max(1, width*v.scale-1), font * v.scale
	}
	return width, font
}

func (v *view) wrapLabel(text string, width, font float32, bold bool) string {
	width, font = v.labelFitMetrics(width, font)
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
