//go:build linux && !android && (amd64 || arm64)

package platform

import (
	"image"
	"strings"
	"time"
	"unicode/utf8"
)

// imeDeferLimit bounds how long state waits for a done event matching the
// latest commit; compositors only send done when the input method acts.
const imeDeferLimit = 200 * time.Millisecond

type waylandIME struct {
	b                             *waylandBackend
	proxy                         uintptr
	window                        *waylandWindow
	enabled, updating, deferState bool
	sent                          waylandTextState
	raw, cooked                   waylandTextState // last host state and its protocol form
	deferUntil                    time.Time
	pending                       waylandComposition
	history                       [8]waylandTextCommit
	visible                       bool
	serial                        uint32
}

type waylandTextState struct {
	active, password, numeric bool
	caret                     image.Rectangle
	text                      string
	anchor, cursor            int
	runeBase                  int
}

type waylandTextCommit struct {
	serial uint32
	state  waylandTextState
}

type waylandComposition struct {
	preedit, commit string
	caret           int
	left, right     int
	committed       bool
}

func (i *waylandIME) open() {
	if i.b.textManager == 0 {
		return
	}
	i.proxy = wlNew(i.b.textManager, zwpTextInputManagerV3GetTextInput, "zwp_text_input_v3", 0, i.b.seat)
	wlListen(i.proxy, i.event)
}

func (i *waylandIME) close() {
	if i.proxy != 0 {
		i.finishComposition()
		wlDrop(i.proxy, zwpTextInputV3Destroy)
	}
	i.proxy, i.window, i.enabled, i.serial = 0, nil, false, 0
	i.sent, i.raw, i.cooked = waylandTextState{}, waylandTextState{}, waylandTextState{}
	i.pending = waylandComposition{}
	i.deferState = false
	clear(i.history[:])
}

func (i *waylandIME) removeWindow(w *waylandWindow) {
	if i.window == w {
		i.window = nil
		i.enabled, i.visible, i.deferState = false, false, false
		i.sent = waylandTextState{}
		i.pending = waylandComposition{}
	}
}

func (w *waylandWindow) TextInput(active bool, caret image.Rectangle) {
	if w.b.ime.proxy == 0 {
		return
	}
	w.textInput.active, w.textInput.caret = active, caret
	if !active {
		w.textInput = waylandTextState{}
	}
	// SetTextInputState follows on toolkit views. Also support hosts that only
	// publish the caret rectangle by sending the coalesced state from service.
	if !active && w.b.ime.window == w {
		w.b.ime.update()
	}
}

func (w *waylandWindow) SetTextInputState(text string, start, end int, password, numeric bool) {
	if w.b.ime.proxy == 0 {
		return
	}
	w.textInput.text, w.textInput.anchor, w.textInput.cursor = text, start, end
	w.textInput.password, w.textInput.numeric = password, numeric
}

func (i *waylandIME) update() {
	w := i.window
	if w == nil || w.closed || i.updating {
		return
	}
	state := w.textInput
	if !state.active || w.hidden {
		if i.enabled {
			i.finishComposition()
			wlRequest(i.proxy, zwpTextInputV3Disable)
			i.commit()
			i.enabled, i.deferState = false, false
			i.sent = waylandTextState{}
			clear(i.history[:])
		}
		return
	}
	if i.deferState {
		if time.Now().Before(i.deferUntil) {
			return
		}
		i.deferState = false
	}
	// The event loop calls update for every event. Reuse the converted state
	// unless the host changed it; equal strings usually share their bytes.
	if state == i.raw {
		state = i.cooked
	} else {
		raw := state
		// The protocol limits surrounding text to 4000 bytes. Never expose passwords.
		state.text, state.anchor, state.cursor, state.runeBase = waylandSurrounding(state.text, state.anchor, state.cursor, state.password)
		i.raw, i.cooked = raw, state
	}
	if i.enabled && state == i.sent {
		return
	}
	if !i.enabled {
		wlRequest(i.proxy, zwpTextInputV3Enable)
		i.enabled = true
	}
	if state.text != i.sent.text || state.anchor != i.sent.anchor || state.cursor != i.sent.cursor || !i.sent.active {
		wlSurrounding(i.proxy, state.text, state.cursor, state.anchor)
	}
	if state.password != i.sent.password || state.numeric != i.sent.numeric || !i.sent.active {
		hint, purpose := uintptr(0), uintptr(zwpTextInputV3ContentPurposeNormal)
		if state.password {
			hint, purpose = zwpTextInputV3ContentHintHiddenText|zwpTextInputV3ContentHintSensitiveData, zwpTextInputV3ContentPurposePassword
		} else if state.numeric {
			purpose = zwpTextInputV3ContentPurposeDigits
		}
		wlRequest(i.proxy, zwpTextInputV3SetContentType, hint, purpose)
	}
	if state.caret != i.sent.caret || !i.sent.active {
		r := state.caret.Add(w.offset)
		scale := int(w.scale)
		wlRequest(i.proxy, zwpTextInputV3SetCursorRectangle, uintptr(r.Min.X*120/scale), uintptr(r.Min.Y*120/scale),
			uintptr(max(1, r.Dx()*120/scale)), uintptr(max(1, r.Dy()*120/scale)))
	}
	i.commit()
	i.sent = state
	i.history[i.serial%uint32(len(i.history))] = waylandTextCommit{i.serial, state}
}

// timeout is the poll timeout in milliseconds for a deferred state update.
func (i *waylandIME) timeout() int {
	if !i.deferState {
		return -1
	}
	return int(max(0, (time.Until(i.deferUntil)+time.Millisecond-1)/time.Millisecond))
}

func (i *waylandIME) commit() {
	wlRequest(i.proxy, zwpTextInputV3Commit)
	i.serial++
}

func waylandRuneOffset(s string, n int) int {
	if n <= 0 {
		return 0
	}
	for index := range s {
		if n == 0 {
			return index
		}
		n--
	}
	return len(s)
}

func waylandSurrounding(s string, anchor, cursor int, password bool) (string, int, int, int) {
	if password || !utf8.ValidString(s) || strings.IndexByte(s, 0) >= 0 {
		return "", 0, 0, 0
	}
	a, c := waylandRuneOffset(s, anchor), waylandRuneOffset(s, cursor)
	if len(s) <= 4000 {
		return s, a, c, 0
	}
	lo, hi := min(a, c), max(a, c)
	if hi-lo > 4000 {
		return "", 0, 0, cursor
	}
	start := max(0, lo-(4000-(hi-lo))/2)
	end := min(len(s), start+4000)
	for start < lo && !utf8.RuneStart(s[start]) {
		start++
	}
	for end > hi && end < len(s) && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[start:end], a - start, c - start, utf8.RuneCountInString(s[:start])
}

func (i *waylandIME) finishComposition() {
	if i.visible && i.window != nil {
		i.visible = false
		i.window.emit(Event{Kind: TextPreedit})
	}
}

func (i *waylandIME) event(_ uintptr, op uint32, raw *uintptr) {
	switch op {
	case zwpTextInputV3EvEnter:
		i.window = i.b.surfaces[*raw]
	case zwpTextInputV3EvLeave:
		i.finishComposition()
		if i.enabled {
			wlRequest(i.proxy, zwpTextInputV3Disable)
			i.commit()
		}
		i.enabled, i.window, i.deferState = false, nil, false
		clear(i.history[:])
		i.pending, i.sent = waylandComposition{}, waylandTextState{}
	case zwpTextInputV3EvPreeditString:
		a := wlArgs(raw, 3)
		i.pending.preedit = wlString(&a[0])
		i.pending.caret = int(int32(a[1]))
	case zwpTextInputV3EvCommitString:
		i.pending.commit, i.pending.committed = wlString(raw), true
	case zwpTextInputV3EvDeleteSurroundingText:
		a := wlArgs(raw, 2)
		i.pending.left, i.pending.right = int(uint32(a[0])), int(uint32(a[1]))
	case zwpTextInputV3EvDone:
		p := i.pending
		i.pending = waylandComposition{}
		w := i.window
		if w == nil || !i.enabled || !w.textInput.active {
			return
		}
		i.updating = true
		defer func() { i.updating = false }()
		i.finishComposition()
		serial := uint32(*raw)
		if p.left != 0 || p.right != 0 {
			h := i.history[serial%uint32(len(i.history))]
			s := h.state
			base := waylandRuneOffset(w.textInput.text, s.runeBase)
			if h.serial == serial && s.text != "" && strings.HasPrefix(w.textInput.text[base:], s.text) {
				start := max(0, min(s.anchor, s.cursor)-p.left)
				end := min(len(s.text), max(s.anchor, s.cursor)+p.right)
				for start > 0 && start < len(s.text) && !utf8.RuneStart(s.text[start]) {
					start--
				}
				for end < len(s.text) && !utf8.RuneStart(s.text[end]) {
					end++
				}
				if end > start {
					w.emit(Event{Kind: TextEdit, Text: p.commit, Start: s.runeBase + utf8.RuneCountInString(s.text[:start]), End: s.runeBase + utf8.RuneCountInString(s.text[:end])})
					p.committed = false
				}
			}
		}
		if p.committed && p.commit != "" {
			w.emit(Event{Kind: Text, Text: p.commit})
		}
		if p.preedit != "" && !w.closed {
			i.visible = true
			w.emit(Event{Kind: TextPreedit, Text: p.preedit, Start: p.caret})
		}
		i.deferState = serial != i.serial
		i.deferUntil = time.Now().Add(imeDeferLimit)
		if !i.deferState {
			i.updating = false
			i.update()
		}
	}
}
