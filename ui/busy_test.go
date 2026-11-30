package ui

import (
	"bytes"
	"slices"
	"testing"
)

func TestBusyKeepsLayoutAndStopsWhenDetached(t *testing.T) {
	for _, control := range []*Element{PrimaryButton("Save", nil), Box(Text("icon")).OnClick(func() {})} {
		root := Column(control)
		h := &delayedHost{Tester: &Tester{Width: 200, Height: 100, Scale: 1, Document: View(root)}}
		h.Document.Mount(h)
		h.Document.live.frame(false)
		original := slices.Clone(h.Snapshot().Pix)
		bounds := control.Bounds()
		control.Busy(true)
		h.Step()
		if h.pending == nil || control.Bounds() != bounds || bytes.Equal(original, h.Snapshot().Pix) {
			t.Fatal("missing indicator or geometry changed")
		}
		first := slices.Clone(h.Snapshot().Pix)
		h.pending()
		h.Step()
		if bytes.Equal(first, h.Snapshot().Pix) {
			t.Fatal("indicator did not rotate")
		}
		control.Busy(false)
		h.Step()
		if h.pending != nil || !bytes.Equal(original, h.Snapshot().Pix) {
			t.Fatal("original control was not restored")
		}
		control.Busy(true)
		h.Step()
		root.Children()
		if h.pending != nil {
			t.Fatal("detached control left animation running")
		}
		h.Close()
	}
}
