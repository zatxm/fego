package ui

import (
	"strings"
	"testing"
)

func TestWrappedMarkdownKeepsTextAndLinkHits(t *testing.T) {
	url := "https://example.test"
	source := strings.Repeat("数据", 20) + " **bold words** [" + strings.Repeat("链接", 25) + "](" + url + ")"
	var opened string
	m := WrappedMarkdown(source, func(link string) { opened = link })
	tester := NewTester(m, 170, 650)
	defer tester.Close()
	p := m.children[0]
	var got strings.Builder
	var link Rect
	for _, run := range p.richWrap.runs {
		got.WriteString(run.text)
		if run.rect.X+run.rect.W > p.rect.W+1 {
			t.Fatal("line overflow", run.rect)
		}
		if p.spans[run.span].Link == url {
			link = run.rect
		}
	}
	if got.String() != p.text || link.Y == 0 || p.rect.H < link.Y+link.H {
		t.Fatal("lost content or lines")
	}
	tester.Click(p.rect.X+link.X+1, p.rect.Y+link.Y+2)
	if opened != url {
		t.Fatal("wrapped link hit the wrong span")
	}
	v := tester.Document.live
	label := WrappedText("")
	for _, piece := range []string{"this is the first", " line of text ", "补充完整一段中文", "\n", strings.Repeat("界", 100)} {
		label.SetText(label.Text() + piece)
		v.reflowLabel(label, 110)
		if want := v.wrapLabel(label.Text(), 110, v.font(label), false); label.wrap.lines != want {
			t.Fatalf("incremental reflow differed from fresh layout")
		}
	}
}

func BenchmarkRichWrap(b *testing.B) {
	sample := strings.Repeat("中文 and words **important** ", 35) + "[long link](https://example.test)"
	m := WrappedMarkdown(sample, nil)
	tester := NewTester(m, 360, 440)
	defer tester.Close()
	v, p := tester.Document.live, m.children[0]
	for _, resize := range []bool{false, true} {
		name := "cached"
		if resize {
			name = "resize"
		}
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				width := float32(360)
				if resize {
					width += float32(i % 2)
				}
				v.reflowRich(p, width)
			}
		})
	}
}
