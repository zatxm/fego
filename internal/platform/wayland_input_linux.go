//go:build linux && !android && (amd64 || arm64)

package platform

import "time"

type waylandInput struct {
	b                                          *waylandBackend
	started                                    bool
	pointer, keyboard, touch, shape            uintptr
	pointerWindow, keyboardWindow, touchWindow *waylandWindow
	serial, enterSerial                        uint32
	x, y, touchX, touchY                                        float32
	axis, ticks, touchPending                                   [2]float32
	touchID                                                     int32
	axisSource                                                  uint32
	axisStop, touchScrolling, pointerPressed                    bool
	pointerMovePending, touchMovePending                        bool
	keys                                       waylandKeys
	repeatRate, repeatDelay                    int32
	repeatKey                                  uint32
	repeatAt                                   time.Time
	cursor                                     waylandCursor
}

func (i *waylandInput) seatEvent(_ uintptr, op uint32, raw *uintptr) {
	if op != wlSeatEvCapabilities {
		return
	}
	caps := *raw
	if caps&wlSeatCapabilityPointer != 0 && i.pointer == 0 {
		i.pointer = wlNew(i.b.seat, wlSeatGetPointer, "wl_pointer", 0)
		wlListen(i.pointer, i.pointerEvent)
		if i.b.cursorManager != 0 {
			i.shape = wlNew(i.b.cursorManager, wpCursorShapeManagerV1GetPointer, "wp_cursor_shape_device_v1", 0, i.pointer)
		}
	} else if caps&wlSeatCapabilityPointer == 0 && i.pointer != 0 {
		i.closePointer()
	}
	if caps&wlSeatCapabilityKeyboard != 0 && i.keyboard == 0 {
		i.keyboard = wlNew(i.b.seat, wlSeatGetKeyboard, "wl_keyboard", 0)
		wlListen(i.keyboard, i.keyboardEvent)
	} else if caps&wlSeatCapabilityKeyboard == 0 && i.keyboard != 0 {
		i.closeKeyboard()
	}
	if caps&wlSeatCapabilityTouch != 0 && i.touch == 0 {
		i.touch = wlNew(i.b.seat, wlSeatGetTouch, "wl_touch", 0)
		wlListen(i.touch, i.touchEvent)
	} else if caps&wlSeatCapabilityTouch == 0 && i.touch != 0 {
		i.closeTouch()
	}
}

func wlRelease(p uintptr, op uint32, minVersion uint32) {
	if p != 0 && wl.version(p) >= minVersion {
		wlDrop(p, op)
	} else {
		wlForget(p)
	}
}

func (i *waylandInput) close() {
	i.closePointer()
	i.closeKeyboard()
	i.closeTouch()
	i.keys.close()
}

func (i *waylandInput) closePointer() {
	wlDrop(i.shape, wpCursorShapeDeviceV1Destroy)
	wlRelease(i.pointer, wlPointerRelease, 3)
	i.cursor.close()
	i.pointerWindow, i.pointer, i.shape = nil, 0, 0
	i.pointerMovePending = false
}

func (i *waylandInput) closeKeyboard() {
	if w := i.keyboardWindow; w != nil {
		w.emit(Event{Kind: Focus})
	}
	wlRelease(i.keyboard, wlKeyboardRelease, 3)
	i.keyboardWindow, i.keyboard, i.repeatAt = nil, 0, time.Time{}
	i.keys.clearMap()
}

func (i *waylandInput) closeTouch() {
	if w := i.touchWindow; w != nil {
		w.emit(Event{Kind: PointerCancel})
	}
	wlRelease(i.touch, wlTouchRelease, 3)
	i.touchWindow, i.touch = nil, 0
	i.touchScrolling, i.touchMovePending = false, false
}

func (i *waylandInput) removeWindow(w *waylandWindow) {
	if i.pointerWindow == w {
		i.pointerWindow = nil
		i.enterSerial = 0
		i.pointerPressed = false
		i.pointerMovePending = false
	}
	if i.keyboardWindow == w {
		i.keyboardWindow = nil
		i.repeatAt = time.Time{}
	}
	if i.touchWindow == w {
		i.touchWindow = nil
		i.touchScrolling = false
		i.touchMovePending = false
	}
}

func wlFixed(v uintptr) float32 { return float32(int32(v)) / 256 }

func (i *waylandInput) pointerEvent(p uintptr, op uint32, raw *uintptr) {
	switch op {
	case wlPointerEvEnter:
		a := wlArgs(raw, 4)
		i.enterSerial = uint32(a[0])
		i.pointerWindow = i.b.surfaces[a[1]]
		i.x, i.y = wlFixed(a[2]), wlFixed(a[3])
		i.cursor.last = ""
		i.pointerMovePending = false
		i.pointerMove()
	case wlPointerEvLeave:
		if w := i.pointerWindow; w != nil {
			w.decorMotion(-1, -1)
			w.decorPressed = 0
			w.emit(Event{Kind: PointerMove, X: -1, Y: -1})
			if i.pointerPressed {
				w.emit(Event{Kind: PointerCancel})
			}
		}
		i.pointerWindow, i.enterSerial, i.pointerPressed, i.pointerMovePending = nil, 0, false, false
		i.axisSource, i.axisStop = 0, false
		clear(i.axis[:])
		clear(i.ticks[:])
	case wlPointerEvMotion:
		a := wlArgs(raw, 3)
		i.x, i.y = wlFixed(a[1]), wlFixed(a[2])
		if wl.version(p) >= 5 {
			i.pointerMovePending = true
		} else {
			i.pointerMovePending = false
			i.pointerMove()
		}
	case wlPointerEvButton:
		a := wlArgs(raw, 4)
		i.serial = uint32(a[0])
		i.b.clipboard.serial()
		i.flushPointerMove()
		w := i.pointerWindow
		if w == nil {
			return
		}
		var button int
		switch a[2] {
		case 0x110:
			button = 1
		case 0x111:
			button = 3
		case 0x112:
			button = 2
		default:
			return
		}
		down := a[3] == wlPointerButtonStatePressed
		wasPressed := i.pointerPressed
		if button == 1 {
			i.pointerPressed = down && w.decorHit(i.x, i.y) == decorContent
		}
		if !wasPressed && w.decorButton(i.x, i.y, button, down, i.serial, uint32(a[1])) {
			return
		}
		ev := i.pointerPosition(w, i.x, i.y)
		ev.Kind, ev.Button = PointerUp, button
		if down {
			ev.Kind = PointerDown
		}
		w.emit(ev)
	case wlPointerEvAxis:
		a := wlArgs(raw, 3)
		if a[1] < 2 {
			i.axis[a[1]] += wlFixed(a[2])
		}
		if wl.version(p) < 5 {
			i.flushScroll()
		}
	case wlPointerEvAxisSource:
		i.axisSource = uint32(*raw)
	case wlPointerEvAxisStop:
		i.axisStop = true
	case wlPointerEvAxisValue120, wlPointerEvAxisDiscrete:
		a := wlArgs(raw, 2)
		if a[0] < 2 {
			value := float32(int32(a[1]))
			if op == wlPointerEvAxisValue120 {
				value /= 120
			}
			i.ticks[a[0]] += 40 * value
		}
	case wlPointerEvFrame:
		i.flushPointerMove()
		i.flushScroll()
	}
}

func (i *waylandInput) flushPointerMove() {
	if !i.pointerMovePending {
		return
	}
	i.pointerMovePending = false
	i.pointerMove()
}

func (i *waylandInput) pointerPosition(w *waylandWindow, x, y float32) Event {
	ev := i.keys.modifiers()
	s := float32(w.scale) / 120
	ev.X, ev.Y = x*s-float32(w.offset.X), y*s-float32(w.offset.Y)
	return ev
}

func (i *waylandInput) pointerMove() {
	w := i.pointerWindow
	if w == nil {
		return
	}
	if w.decorMotion(i.x, i.y) && !i.pointerPressed {
		w.emit(Event{Kind: PointerMove, X: -1, Y: -1})
		return
	}
	ev := i.pointerPosition(w, i.x, i.y)
	ev.Kind = PointerMove
	w.emit(ev)
}

func (i *waylandInput) flushScroll() {
	x, y := i.axis[1], i.axis[0]
	discrete := i.ticks[0] != 0 || i.ticks[1] != 0
	if i.ticks[0] != 0 {
		y = i.ticks[0]
	}
	if i.ticks[1] != 0 {
		x = i.ticks[1]
	}
	stop := i.axisStop
	i.axisStop = false
	clear(i.axis[:])
	clear(i.ticks[:])
	if w := i.pointerWindow; w != nil && (x != 0 || y != 0) && w.decorHit(i.x, i.y) == decorContent {
		ev := i.pointerPosition(w, i.x, i.y)
		s := float32(w.scale) / 120
		ev.Kind, ev.DX, ev.DY = Scroll, x*s, y*s
		if !discrete && i.axisSource != 0 {
			ev.ScrollPhase = 1
		}
		w.emit(ev)
	} else if stop && w != nil && w.decorHit(i.x, i.y) == decorContent {
		ev := i.pointerPosition(w, i.x, i.y)
		ev.Kind, ev.ScrollPhase = Scroll, 2
		w.emit(ev)
		i.axisSource = 0
	}
}

func (i *waylandInput) keyboardEvent(_ uintptr, op uint32, raw *uintptr) {
	switch op {
	case wlKeyboardEvKeymap:
		a := wlArgs(raw, 3)
		i.repeatAt = time.Time{}
		i.keys.setMap(uint32(a[0]), int(int32(a[1])), int(uint32(a[2])))
	case wlKeyboardEvEnter:
		a := wlArgs(raw, 3)
		i.keyboardWindow = i.b.surfaces[a[1]]
		if w := i.keyboardWindow; w != nil {
			w.emit(Event{Kind: Focus, Focused: true})
		}
	case wlKeyboardEvLeave:
		i.repeatAt = time.Time{}
		if i.keys.compose != 0 {
			xkb.reset(i.keys.compose)
		}
		if w := i.keyboardWindow; w != nil {
			w.emit(Event{Kind: Focus})
		}
		i.keyboardWindow = nil
	case wlKeyboardEvModifiers:
		a := wlArgs(raw, 5)
		i.keys.setModifiers(uint32(a[1]), uint32(a[2]), uint32(a[3]), uint32(a[4]))
	case wlKeyboardEvRepeatInfo:
		a := wlArgs(raw, 2)
		i.repeatRate = max(0, min(1000, int32(a[0])))
		i.repeatDelay = max(0, min(5000, int32(a[1])))
		if i.repeatRate == 0 {
			i.repeatAt = time.Time{}
		}
	case wlKeyboardEvKey:
		a := wlArgs(raw, 4)
		i.serial = uint32(a[0])
		i.b.clipboard.serial()
		key, down := uint32(a[2]), a[3] == wlKeyboardKeyStatePressed
		if down && i.repeatRate > 0 && i.keys.keymap != 0 && xkb.repeats(i.keys.keymap, key+8) != 0 {
			i.repeatKey = key
			i.repeatAt = time.Now().Add(time.Duration(i.repeatDelay) * time.Millisecond)
		} else if !down && i.repeatKey == key {
			i.repeatAt = time.Time{}
		}
		i.sendKey(key, down, false)
	}
}

func (i *waylandInput) sendKey(key uint32, down, auto bool) {
	if w := i.keyboardWindow; w != nil {
		ev, text := i.keys.event(key, down, auto)
		if ev.Key != "" {
			w.emit(ev)
		}
		if text != "" && !w.closed {
			w.b.ime.finishComposition()
			w.emit(Event{Kind: Text, Text: text})
		}
	}
}

func (i *waylandInput) timeout() int {
	if i.repeatAt.IsZero() {
		return -1
	}
	return int(max(0, (time.Until(i.repeatAt)+time.Millisecond-1)/time.Millisecond))
}

func (i *waylandInput) repeat(now time.Time) {
	if i.repeatAt.IsZero() || now.Before(i.repeatAt) {
		return
	}
	i.repeatAt = now.Add(time.Second / time.Duration(i.repeatRate))
	i.sendKey(i.repeatKey, true, true)
}

func (i *waylandInput) touchEvent(_ uintptr, op uint32, raw *uintptr) {
	switch op {
	case wlTouchEvDown:
		a := wlArgs(raw, 6)
		if i.touchWindow != nil {
			return
		}
		w := i.b.surfaces[a[2]]
		if w == nil {
			return
		}
		i.serial = uint32(a[0])
		i.b.clipboard.serial()
		i.touchWindow, i.touchID = w, int32(a[3])
		i.touchX, i.touchY = wlFixed(a[4]), wlFixed(a[5])
		i.touchScrolling, i.touchMovePending = false, false
		if w.decorButton(i.touchX, i.touchY, 1, true, i.serial, uint32(a[1])) {
			return
		}
		ev := i.pointerPosition(w, i.touchX, i.touchY)
		ev.Kind, ev.Button = PointerDown, 1
		w.emit(ev)
	case wlTouchEvMotion:
		a := wlArgs(raw, 4)
		w := i.touchWindow
		if w == nil || int32(a[1]) != i.touchID {
			return
		}
		i.touchPending = [2]float32{wlFixed(a[2]), wlFixed(a[3])}
		i.touchMovePending = true
	case wlTouchEvFrame:
		i.flushTouchScroll()
	case wlTouchEvUp:
		a := wlArgs(raw, 3)
		w := i.touchWindow
		if w == nil || int32(a[2]) != i.touchID {
			return
		}
		i.flushTouchScroll()
		i.touchWindow = nil
		if i.touchScrolling {
			i.touchScrolling = false
			if w.decorHit(i.touchX, i.touchY) == decorContent {
				ev := i.pointerPosition(w, i.touchX, i.touchY)
				ev.Kind, ev.ScrollPhase = Scroll, 2
				w.emit(ev)
			}
			return
		}
		if w.decorButton(i.touchX, i.touchY, 1, false, uint32(a[0]), uint32(a[1])) {
			return
		}
		ev := i.pointerPosition(w, i.touchX, i.touchY)
		ev.Kind, ev.Button = PointerUp, 1
		w.emit(ev)
	case wlTouchEvCancel:
		i.touchScrolling, i.touchMovePending = false, false
		if w := i.touchWindow; w != nil {
			w.emit(Event{Kind: PointerCancel})
			i.touchWindow = nil
		}
	}
}

func (i *waylandInput) flushTouchScroll() {
	if !i.touchMovePending {
		return
	}
	i.touchMovePending = false
	w := i.touchWindow
	if w == nil {
		return
	}
	x, y := i.touchPending[0], i.touchPending[1]
	if !i.touchScrolling {
		if (x-i.touchX)*(x-i.touchX)+(y-i.touchY)*(y-i.touchY) < 36 {
			return
		}
		i.touchScrolling = true
		w.emit(Event{Kind: PointerCancel})
	}
	ev := i.pointerPosition(w, i.touchX, i.touchY)
	s := float32(w.scale) / 120
	ev.Kind, ev.ScrollPhase, ev.DX, ev.DY = Scroll, 1, (i.touchX-x)*s, (i.touchY-y)*s
	w.emit(ev)
	i.touchX, i.touchY = x, y
}
