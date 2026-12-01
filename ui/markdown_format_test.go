package ui

import (
	"strings"
	"testing"
)

func TestMarkdownFormattingSelectionAndUndo(t *testing.T) {
	for _, test := range []struct{ action, want string }{
		{"heading", "# 你界"}, {"bold", "你**界**"}, {"italic", "你*界*"}, {"code", "你`界`"},
		{"fence", "你\n```\n界\n```"}, {"bullets", "- 你界"}, {"numbers", "1. 你界"}, {"tasks", "- [ ] 你界"},
		{"quote", "> 你界"}, {"link", "你[界](https://)"}, {"table", "你\n| 界 | B |\n| --- | --- |\n|   |   |"},
		{"rule", "你界\n---\n"},
	} {
		input := TextArea("你界")
		v := NewTester(input, 400, 160)
		input.own().anchor, input.own().cursor = 2, 1
		if !input.FormatMarkdown(test.action, "文本") || input.Text() != test.want || !input.ContainsFocus() {
			t.Fatalf("%s: %q", test.action, input.Text())
		}
		v.Key("z", false, true)
		if input.Text() != "你界" {
			t.Fatalf("%s undo: %q", test.action, input.Text())
		}
		input.ReadOnly(true)
		if input.FormatMarkdown("bold", "文本") {
			t.Fatal("read-only input modified")
		}
		v.Close()
	}
	e := Editor("first\nsecond\nthird")
	v := NewTester(e.Element, 450, 300)
	defer v.Close()
	e.SetSelections(Selection{0, 13})
	e.Input.FormatMarkdown("numbers", "")
	if e.Text() != "1. first\n2. second\nthird" {
		t.Fatal(e.Text())
	}
}

func TestMarkdownFormatPreview(t *testing.T) {
	src := "# **header**\n*italic*\n> text\n- [ ] task\n- [x] done\n| A | B |\n| --- | --- |\n| a\\|b | c |\nend"
	md := WrappedMarkdown(src, nil)
	v := NewTester(md, 480, 600)
	defer v.Close()
	if len(md.children) != 7 || md.children[0].Text() != "header" || !md.children[1].spans[0].Italic ||
		md.children[2].children[0].Text() != "│" || md.children[3].children[0].Text() != "☐" ||
		md.children[4].children[0].Text() != "☑" || md.children[5].kind != kTable ||
		strings.Join(md.children[5].rows[0], ":") != "a|b:c" || md.children[6].Text() != "end" {
		t.Fatal("invalid rich preview")
	}
}

func TestMarkdownPreviewRetainsVisiblePrefix(t *testing.T) {
	source := strings.Repeat("line of text\n", 12000)
	p := MarkdownPreview(source, nil)
	v := NewTester(p.Element, 300, 220)
	defer v.Close()
	first := p.list.rows[0]
	if first == nil || len(p.list.rows) > 30 {
		t.Fatal("preview eagerly mounted offscreen blocks")
	}
	p.SetMarkdown(source + "**last**")
	v.Step()
	if first != p.list.rows[0] || len(p.list.rows) > 30 {
		t.Fatal("append rebuilt the visible prefix")
	}
	p.SetMarkdown("short")
	v.Step()
	if len(p.blocks) != 1 || p.list.rows[0] == first || cap(p.blocks) > 100 {
		t.Fatal("preview kept obsolete blocks")
	}
}
