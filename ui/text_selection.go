package ui

import (
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/zatxm/fego/v26"
)

type selectionRun struct {
	element *Element
	rect    Rect // relative to the label, including the rendered line offset
	text    string
	start   int // byte offset in the selection's plain text
	bold    bool
}

// Keep geometry only for the focused selectable element, even when a scroll
// view contains many selectable messages.
type textSelection struct {
	owner         *Element
	text          string
	anchor, caret int
	runs          []selectionRun
	labels        map[*Element][2]int
	maxRunH       float32
	sortedY       bool
}

func visitSelectionLabels(e *Element, visit func(*Element)) {
	if e.has(flagHidden) {
		return
	}
	if (e.kind == kText || e.kind == kRichText) && e.text != "" {
		visit(e)
		return
	}
	for _, child := range e.children {
		visitSelectionLabels(child, visit)
	}
}

func (v *view) layoutTextSelection() {
	s := v.textSelect
	clear(s.runs)
	s.runs = s.runs[:0]
	clear(s.labels)
	var labelCount, runCount, textBytes int
	visitSelectionLabels(s.owner, func(e *Element) {
		labelCount++
		textBytes += len(e.text)
		switch {
		case e.richWrap != nil:
			runCount += len(e.richWrap.runs)
		case e.kind == kRichText:
			runCount += len(e.spans)
		default:
			runCount += strings.Count(v.labelText(e), "\n") + 1
		}
	})
	s.runs = slices.Grow(s.runs, runCount)
	if s.labels == nil {
		s.labels = make(map[*Element][2]int, labelCount)
	}
	var text strings.Builder
	if labelCount > 1 {
		text.Grow(textBytes + labelCount - 1)
	}
	var next string
	var previous *Element
	visitSelectionLabels(s.owner, func(e *Element) {
		start := 0
		if labelCount == 1 {
			next = e.text
		} else {
			if previous != nil {
				if e.rect.Y == previous.rect.Y {
					text.WriteByte(' ')
				} else {
					text.WriteByte('\n')
				}
			}
			start = text.Len()
			text.WriteString(e.text)
		}
		first := len(s.runs)
		v.appendSelectionRuns(s, e, start)
		s.labels[e] = [2]int{first, len(s.runs)}
		previous = e
	})
	if text.Len() > 0 {
		next = text.String()
	}
	if !strings.HasPrefix(next, s.text) {
		s.anchor, s.caret = 0, 0
	}
	s.text = next
	s.sortedY, s.maxRunH = true, 0
	for i := range s.runs {
		r := &s.runs[i]
		s.maxRunH = max(s.maxRunH, r.rect.H)
		if i > 0 {
			prev := s.runs[i-1].element.rect.Y + s.runs[i-1].rect.Y
			if r.element.rect.Y+r.rect.Y < prev {
				s.sortedY = false
			}
		}
	}
}

func (v *view) appendSelectionRuns(s *textSelection, e *Element, start int) {
	font := v.font(e)
	add := func(text string, rect Rect, bold bool) {
		s.runs = append(s.runs, selectionRun{e, rect, text, start, bold})
		start += len(text)
	}
	if e.has(flagPlainMarkdown) {
		w, h := v.text.Measure(e.text, font, e.style.has(styleBold))
		add(e.text, Rect{0, 0, w, h}, e.style.has(styleBold))
		return
	}
	if e.kind == kRichText {
		if layout := e.richWrap; layout != nil {
			for _, run := range layout.runs {
				add(run.text, run.rect, e.spans[run.span].Bold || e.style.has(styleBold))
			}
			return
		}
		var x float32
		for _, span := range e.spans {
			bold := span.Bold || e.style.has(styleBold)
			w, h := v.text.Measure(span.Text, font, bold)
			add(span.Text, Rect{x, 0, w, h}, bold)
			x += w
		}
		return
	}
	lines := v.labelText(e)
	_, height := v.text.Measure(lines, font, e.style.has(styleBold))
	_, lineH := v.text.Measure("Ag", font*v.scale, e.style.has(styleBold))
	lineH /= v.scale
	y := (e.rect.H - height) / 2
	origin := start
	for line := range strings.SplitSeq(lines, "\n") {
		w, _ := v.text.Measure(line, font*v.scale, e.style.has(styleBold))
		add(line, Rect{0, y, w / v.scale, lineH}, e.style.has(styleBold))
		if offset := start - origin; offset < len(e.text) && e.text[offset] == '\n' {
			start++ // A soft wrap draws a newline without adding it to the copied text.
		}
		y += lineH
	}
}

func (v *view) beginTextSelection(e *Element, x, y float32, extend bool) {
	if v.textSelect == nil {
		v.textSelect = &textSelection{owner: e}
		v.layoutTextSelection()
		extend = false
	}
	s := v.textSelect
	s.caret = v.selectionPosition(x, y)
	if !extend {
		s.anchor = s.caret
	}
}

func (v *view) selectionPosition(x, y float32) int {
	s := v.textSelect
	if len(s.runs) == 0 || y < s.owner.rect.Y {
		return 0
	}
	if y >= s.owner.rect.Y+s.owner.rect.H {
		return len(s.text)
	}
	bestIdx := 0
	best := &s.runs[0]
	closestY, closestX := float32(math.MaxFloat32), float32(math.MaxFloat32)
	consider := func(i int) {
		run := &s.runs[i]
		rx, ry := run.element.rect.X+run.rect.X, run.element.rect.Y+run.rect.Y
		dx, dy := max(0, rx-x, x-rx-run.rect.W), max(0, ry-y, y-ry-run.rect.H)
		if dy < closestY || (dy == closestY && (dx < closestX || dx == closestX && i < bestIdx)) {
			best, bestIdx, closestY, closestX = run, i, dy, dx
		}
	}
	if s.sortedY && len(s.runs) > 32 {
		idx := sort.Search(len(s.runs), func(i int) bool {
			r := &s.runs[i]
			return r.element.rect.Y+r.rect.Y >= y
		})
		for j := idx; j < len(s.runs); j++ {
			ry := s.runs[j].element.rect.Y + s.runs[j].rect.Y
			if bestIdx < len(s.runs) && closestY < float32(math.MaxFloat32) && ry-y > closestY {
				break
			}
			consider(j)
		}
		for j := min(idx-1, len(s.runs)-1); j >= 0; j-- {
			ry := s.runs[j].element.rect.Y + s.runs[j].rect.Y
			if closestY < float32(math.MaxFloat32) && y-(ry+s.maxRunH) > closestY {
				break
			}
			consider(j)
		}
	} else {
		for i := range s.runs {
			consider(i)
		}
	}
	font := v.font(best.element) * v.scale
	runes := v.text.Hit(best.text, font, best.bold, (x-best.element.rect.X-best.rect.X)*v.scale)
	return best.start + runeByteOffset(best.text, runes)
}

func (v *view) extendTextSelection(x, y float32) {
	s := v.textSelect
	pos := v.selectionPosition(x, y)
	if s.caret == pos {
		return
	}
	oldCaret := s.caret
	s.caret = pos
	if v.needsLayout || v.size.Empty() || len(s.runs) == 0 {
		v.repaint(s.owner, false)
		return
	}
	diffLo, diffHi := min(oldCaret, pos), max(oldCaret, pos)
	i := sort.Search(len(s.runs), func(k int) bool {
		r := &s.runs[k]
		return r.start+len(r.text) > diffLo
	})
	v.scrolling = nil
	damaged := false
	for ; i < len(s.runs); i++ {
		run := &s.runs[i]
		if run.start >= diffHi {
			break
		}
		a := max(0, diffLo-run.start)
		b := min(len(run.text), diffHi-run.start)
		if a >= b {
			continue
		}
		font := v.font(run.element) * v.scale
		x1, _ := v.text.Measure(run.text[:a], font, run.bold)
		x2, _ := v.text.Measure(run.text[:b], font, run.bold)
		r := Rect{run.element.rect.X + run.rect.X + x1/v.scale, run.element.rect.Y + run.rect.Y, (x2 - x1) / v.scale, run.rect.H}
		v.damage(r.intersect(run.element.clip).pixels(v.scale).Inset(-2))
		damaged = true
	}
	if damaged {
		v.host.Invalidate()
	}
}

func (v *view) textSelectionKey(e *Element, event fego.Event) bool {
	if !event.Control && !event.Super {
		return false
	}
	s := v.textSelect
	switch strings.ToLower(event.Key) {
	case "a":
		if s == nil {
			s = &textSelection{owner: e}
			v.textSelect = s
			v.layoutTextSelection()
		}
		s.anchor, s.caret = 0, len(s.text)
		v.repaint(e, false)
	case "c":
		if s != nil && s.anchor != s.caret {
			start, end := min(s.anchor, s.caret), max(s.anchor, s.caret)
			v.host.SetClipboard(s.text[start:end])
		}
	default:
		return false
	}
	return true
}

func (v *view) paintTextSelection(p *Painter, e *Element) {
	s := v.textSelect
	if s == nil || s.anchor == s.caret {
		return
	}
	start, end := min(s.anchor, s.caret), max(s.anchor, s.caret)
	runs := s.labels[e]
	for _, run := range s.runs[runs[0]:runs[1]] {
		a, b := max(0, start-run.start), min(len(run.text), end-run.start)
		y := e.rect.Y + run.rect.Y
		if a >= b || y*v.scale >= float32(p.clip.Max.Y) || (y+run.rect.H)*v.scale <= float32(p.clip.Min.Y) {
			continue
		}
		font := v.font(e) * v.scale
		x1, _ := v.text.Measure(run.text[:a], font, run.bold)
		x2, _ := v.text.Measure(run.text[:b], font, run.bold)
		p.Rect(Rect{e.rect.X + run.rect.X + x1/v.scale, y, (x2 - x1) / v.scale, run.rect.H},
			mix(v.theme.Surface, v.theme.Accent, .24))
	}
}
