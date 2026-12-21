package ui

import (
	"math"
	"strconv"
)

type Slice struct {
	Label string
	Value float64
	Color Color
}

// PieChart displays positive finite values and reports slice selection by index.
func PieChart(slices []Slice, onSelect func(int)) *Element {
	type wedge struct {
		Slice
		end   float64
		index int
	}
	var parts []wedge
	largest := float64(0)
	for _, part := range slices {
		if finiteValue(part.Value) {
			largest = max(largest, part.Value)
		}
	}
	total := float64(0)
	if largest > 0 {
		for i, part := range slices {
			if part.Value > 0 && finiteValue(part.Value) {
				total += part.Value / largest
				parts = append(parts, wedge{part, total, i})
			}
		}
	}
	for i := range parts {
		parts[i].end /= total
	}
	selected, hovered := -1, -1
	var paths []Path
	var size, tipRect Rect
	var hasTipRect bool
	var cx, cy, radius float32
	canvas := chartCanvas(420, 280, func(p *Painter) {
		bounds, theme := p.Bounds(), p.Theme()
		if len(parts) == 0 {
			p.Label("No data", 12, 12, 14, theme.Muted, false)
			return
		}
		legendTop := drawChartLegend(p, len(parts), func(i int) (string, Color) {
			return parts[i].Label, chartInk(theme, parts[i].Color, i)
		})
		if bounds != size || len(paths) == 0 {
			size = bounds
			cx, cy = bounds.W/2, legendTop/2
			radius = max(0, min(cx, cy)-20)
			paths = make([]Path, len(parts))
			start := float64(0)
			for i, part := range parts {
				path := &paths[i]
				path.MoveTo(cx, cy)
				steps := int(max(2, math.Ceil((part.end-start)*128)))
				for j := range steps + 1 {
					offset := start + (part.end-start)*float64(j)/float64(steps)
					s, c := math.Sincos(offset*2*math.Pi - math.Pi/2)
					path.LineTo(cx+radius*float32(c), cy+radius*float32(s))
				}
				path.Close()
				start = part.end
			}
		}
		for i, part := range parts {
			p.FillPath(&paths[i], chartInk(theme, part.Color, i))
		}
		active := hovered
		if active < 0 {
			active = selected
		}
		tipRect = Rect{}
		hasTipRect = true
		if active >= 0 {
			part := parts[active]
			ink := chartInk(theme, part.Color, active)
			p.StrokePath(&paths[active], 2, ink)
			entries := [1]chartTooltipEntry{{"Value", strconv.FormatFloat(part.Value, 'g', 6, 64), ink}}
			tipRect = drawChartTooltip(p, cx, cy-radius/2, part.Label, entries[:])
		}
	}).Label("Pie chart")
	damageActiveChange := func(oldActive, newActive int, touchAccess bool) {
		v := canvas.view
		if v == nil {
			return
		}
		if touchAccess {
			v.accessDirty = true
		}
		if v.needsLayout || v.size.Empty() || !hasTipRect || len(paths) != len(parts) || size.W <= 0 || size.H <= 0 {
			v.repaint(canvas, false)
			return
		}
		v.scrolling = nil
		clip := canvas.clip.pixels(v.scale)
		damageLocal := func(r Rect) {
			if r.W <= 0 || r.H <= 0 {
				return
			}
			r.X += canvas.rect.X
			r.Y += canvas.rect.Y
			v.damage(r.pixels(v.scale).Inset(-1).Intersect(clip))
		}
		if oldActive != newActive {
			if oldActive >= 0 && oldActive < len(paths) {
				pt := &paths[oldActive]
				damageLocal(Rect{pt.min.X - 4, pt.min.Y - 4, pt.max.X - pt.min.X + 8, pt.max.Y - pt.min.Y + 8})
			}
			if newActive >= 0 && newActive < len(paths) {
				pt := &paths[newActive]
				damageLocal(Rect{pt.min.X - 4, pt.min.Y - 4, pt.max.X - pt.min.X + 8, pt.max.Y - pt.min.Y + 8})
			}
		}
		oldTip := tipRect
		var nextTip Rect
		if newActive >= 0 && newActive < len(parts) {
			part := parts[newActive]
			ink := chartInk(v.theme, part.Color, newActive)
			entries := [1]chartTooltipEntry{{"Value", strconv.FormatFloat(part.Value, 'g', 6, 64), ink}}
			lp := Painter{bounds: Rect{W: canvas.rect.W, H: canvas.rect.H}, text: v.text, mono: &v.mono, theme: v.theme}
			nextTip = chartTooltipBox(&lp, cx, cy-radius/2, part.Label, entries[:])
		}
		tipRect = nextTip
		if oldTip.W > 0 && oldTip.H > 0 {
			damageLocal(Rect{oldTip.X - 6, oldTip.Y - 4, oldTip.W + 12, oldTip.H + 12})
		}
		if nextTip.W > 0 && nextTip.H > 0 {
			damageLocal(Rect{nextTip.X - 6, nextTip.Y - 4, nextTip.W + 12, nextTip.H + 12})
		}
		v.host.Invalidate()
	}
	activePart := func() int {
		if hovered >= 0 {
			return hovered
		}
		return selected
	}
	selectPart := func(i int) {
		if i < 0 || i >= len(parts) || selected == i {
			return
		}
		oldActive := activePart()
		selected = i
		damageActiveChange(oldActive, activePart(), true)
		if onSelect != nil {
			onSelect(parts[i].index)
		}
	}
	partAt := func(x, y float32) int {
		dx, dy := float64(x-cx), float64(y-cy)
		if radius <= 0 || dx*dx+dy*dy > float64(radius*radius) {
			return -1
		}
		turn := math.Atan2(dx, -dy) / (2 * math.Pi)
		if turn < 0 {
			turn++
		}
		for i, part := range parts {
			if turn < part.end {
				return i
			}
		}
		return -1
	}
	state := canvas.ownCanvas()
	state.onPoint = func(x, y float32) { selectPart(partAt(x, y)) }
	state.onHover = func(x, y float32) {
		if i := partAt(x, y); i != hovered {
			oldActive := activePart()
			hovered = i
			damageActiveChange(oldActive, activePart(), false)
		}
	}
	state.onNavigate = func(key string) {
		switch key {
		case "ArrowLeft", "ArrowUp":
			selectPart(max(0, selected-1))
		case "ArrowRight", "ArrowDown":
			selectPart(min(len(parts)-1, selected+1))
		case "Home":
			selectPart(0)
		case "End":
			selectPart(len(parts) - 1)
		}
	}
	return canvas
}
