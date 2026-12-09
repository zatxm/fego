package ui

import (
	"math"
	"time"
)

type busyIndicator struct {
	phase  int
	cancel func()
}

func (b *busyIndicator) stop() {
	if b.cancel != nil {
		b.cancel()
		b.cancel = nil
	}
}

// Busy replaces a button label or box content with a rotating indicator without
// changing its size or accessibility label. Use Disabled separately to control input.
func (e *Element) Busy(on bool) *Element {
	if (e.busy != nil) == on || (e.kind != kButton && e.kind != kBox) {
		return e
	}
	if on {
		e.own().busy = &busyIndicator{}
	} else {
		e.busy.stop()
		e.busy = nil
	}
	e.touch(false)
	return e
}

func (v *view) paintBusy(p *Painter, e *Element, r Rect, ink Color) {
	b := e.busy
	radius := min(float32(7), min(r.W, r.H)/2-2)
	if radius <= 0 {
		return
	}
	for i := range 8 {
		angle := float64(i+b.phase) * math.Pi / 4
		c := ink
		c.A = uint8(int(c.A) * (i + 2) / 9)
		x, y := float32(math.Cos(angle)), float32(math.Sin(angle))
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		p.Line(cx+(radius-2)*x, cy+(radius-2)*y, cx+radius*x, cy+radius*y, 1.8, c)
	}
	if fc, ok := v.host.(frameClock); ok && b.cancel == nil {
		lastTick := time.Now()
		b.cancel = fc.OnFrame(func(now time.Time) {
			if e.view != v || e.busy != b {
				b.stop()
				return
			}
			if now.Sub(lastTick) >= 90*time.Millisecond {
				lastTick = now
				b.phase = (b.phase + 1) % 8
				v.repaint(e, false)
			}
		})
	} else if clock, ok := v.host.(animationClock); ok && b.cancel == nil {
		b.cancel = clock.After(90*time.Millisecond, func() {
			b.cancel = nil
			if e.view == v && e.busy == b {
				b.phase = (b.phase + 1) % 8
				v.repaint(e, false)
			}
		})
	}
}
