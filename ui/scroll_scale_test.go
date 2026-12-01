package ui

import (
	"fmt"
	"testing"

	"github.com/zatxm/fego/v26"
)

func TestScrollCopiesMatchRepaintAtFractionalScales(t *testing.T) {
	scenes := []struct {
		name  string
		rows  bool
		build func() *Element
	}{
		{"list", true, func() *Element {
			return List(100000, func(i int) string { return fmt.Sprint("Row ", i, " 中文 text") }).Fill()
		}},
		{"table", true, func() *Element {
			rows := make([][]string, 3000)
			for i := range rows {
				rows[i] = []string{fmt.Sprint(i), fmt.Sprint("Name ", i), "Ready"}
			}
			return Table([]ColumnDef{{Title: "ID", Width: 70}, {Title: "Name"}, {Title: "State", Width: 120}}, rows).Fill()
		}},
		{"view", false, func() *Element {
			var items []*Element
			for i := range 400 {
				items = append(items, Text(fmt.Sprint("Paragraph ", i, " with some words")).Background(RGB(250, 250, 250)))
			}
			return ScrollView(Column(items...)).Fill().Background(RGB(255, 255, 255))
		}},
	}
	for _, scene := range scenes {
		for _, scale := range []float32{1.5, 2.25, 2.75} {
			// Wheel steps and fractional finger movements.
			for _, dy := range []float32{40, 13.7} {
				w, h := int(300*scale), int(400*scale)
				host := &regionScreen{scrollScreen: &scrollScreen{Tester: &Tester{Document: View(scene.build()), Width: w, Height: h, Scale: scale}, supported: true}}
				host.Document.Mount(host)
				host.Document.live.frame(false)
				for i := range 120 {
					step := dy
					if i >= 60 {
						step = -dy / 2
					}
					copies := host.copies
					host.Send(fego.Event{Kind: fego.Scroll, X: 10, Y: 10, DY: step})
					if scene.rows && host.copies == copies {
						t.Fatalf("%s at %.2f repainted step %d instead of copying rows", scene.name, scale, i)
					}
					checkRegionPixels(t, host)
				}
				host.Close()
			}
		}
	}
}
