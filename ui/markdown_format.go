package ui

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// FormatMarkdown applies a toolbar action to the primary selection in a mounted
// multiline input, as one undoable edit. placeholder is selected for immediate
// typing when the action needs empty text. Supported actions are heading, bold,
// italic, code, fence, bullets, numbers, tasks, quote, link, table and rule.
func (e *Element) FormatMarkdown(action, placeholder string) bool {
	v := e.view
	if v == nil || !v.available(e) || !e.multiline || e.readOnly || e.password || (e.kind != kInput && e.kind != kEditor) {
		return false
	}
	a, b := min(e.anchor, e.cursor), max(e.anchor, e.cursor)
	start := runeByteOffset(e.text, a)
	end := start + runeByteOffset(e.text[start:], b-a)
	value := e.text[start:end]
	before, after := "", ""
	selection := -1
	switch action {
	case "bold", "italic", "code", "link":
		if value == "" {
			value = placeholder
		}
		switch action {
		case "bold":
			before, after = "**", "**"
		case "italic":
			before, after = "*", "*"
		case "code":
			before, after = "`", "`"
		case "link":
			before, after = "[", "](https://)"
			if a != b {
				selection = utf8.RuneCountInString("[" + value + "](")
			}
		}
	case "heading", "bullets", "numbers", "tasks", "quote":
		// Prefix complete selected lines, excluding the next line when the
		// selection ends on its first character.
		if end > start && e.text[end-1] == '\n' {
			end--
		} else if next := strings.IndexByte(e.text[end:], '\n'); next >= 0 {
			end += next
		} else {
			end = len(e.text)
		}
		start = strings.LastIndexByte(e.text[:start], '\n') + 1
		value = e.text[start:end]
		if value == "" {
			value = placeholder
		}
		prefix := map[string]string{"heading": "# ", "bullets": "- ", "numbers": "1. ", "tasks": "- [ ] ", "quote": "> "}[action]
		before = prefix
		if strings.Contains(value, "\n") {
			lines := strings.Split(value, "\n")
			for i := 1; i < len(lines); i++ {
				if action == "numbers" {
					prefix = strconv.Itoa(i+1) + ". "
				}
				lines[i] = prefix + lines[i]
			}
			value = strings.Join(lines, "\n")
		}
	case "fence", "table", "rule":
		switch action {
		case "fence":
			before, after = "```\n", "\n```"
			if value == "" {
				value = placeholder
			}
		case "table":
			before, after = "| ", " | B |\n| --- | --- |\n|   |   |"
			if value == "" {
				value = "A"
			} else {
				value = strings.NewReplacer("|", "\\|", "\n", " ").Replace(value)
			}
		case "rule":
			// Insert after the selected text, preserving its contents.
			start = end
			value = ""
			before = "---\n"
		}
		if start > 0 && e.text[start-1] != '\n' {
			before = "\n" + before
		}
		if end < len(e.text) && e.text[end] != '\n' && action != "rule" {
			after += "\n"
		}
	default:
		return false
	}
	add := before + value + after
	base := utf8.RuneCountInString(e.text[:start])
	if len(add) > 4<<20 || base+utf8.RuneCountInString(add)+utf8.RuneCountInString(e.text[end:]) > 1<<20 {
		return false
	}
	lo := base + utf8.RuneCountInString(before)
	hi := lo + utf8.RuneCountInString(value)
	if selection >= 0 {
		lo, hi = base+selection, base+selection+len("https://")
	}
	v.focus(e)
	if e.editor != nil {
		e.editor.extra = nil
	}
	e.own().anchor, e.own().cursor = base, base+utf8.RuneCountInString(e.text[start:end])
	v.replaceSelection(e, add)
	if e.view == v && v.available(e) {
		e.own().anchor, e.own().cursor = lo, hi
		if e.kind == kEditor {
			v.revealEditorCaret(e)
		}
		v.updateCaret()
		e.touch(false)
	}
	return true
}
