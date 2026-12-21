package ui

import (
	"net/url"
	"slices"
	"strconv"
	"strings"
)

type Tab struct {
	Title   string
	Content *Element
}

// TabView retains every page; changing tabs preserves each page's input state.
type TabView struct {
	*Element
	pages, buttons []*Element
}

func Tabs(tabs ...Tab) *TabView {
	t := &TabView{Element: Column()}
	bar := Row().Gap(0).Padding(3).Height(36).Radius(10)
	bar.style.tone = subtleSurface
	for i, tab := range tabs {
		i := i
		button := Button(tab.Title, func() {
			if t.selected != i {
				t.SetSelected(i)
				if t.onSelect != nil {
					t.onSelect(i)
				}
			}
		})
		button.style.button = tabButton
		button.Height(30).Radius(8)
		t.buttons = append(t.buttons, button)
		t.pages = append(t.pages, tab.Content)
		bar.Append(button)
	}
	t.Children(append([]*Element{Row(bar)}, t.pages...)...)
	wireButtonNavigation(t.buttons)
	if len(tabs) > 0 {
		t.SetSelected(0)
	}
	return t
}

func (t *TabView) SetSelected(index int) *TabView {
	if index < 0 || index >= len(t.pages) {
		panic("ui: tab selection outside pages")
	}
	t.own().selected = index
	for i, page := range t.pages {
		page.Hidden(i != index)
		t.buttons[i].setFlag(flagPrimary, i == index)
		t.buttons[i].touch(false)
	}
	return t
}

func (t *TabView) OnSelect(fn func(int)) *TabView { t.own().onSelect = fn; return t }

// Segments is a mutually exclusive group of ordinary keyboard-focusable buttons.
type Segments struct {
	*Element
	buttons []*Element
}

func Segmented(options []string, selected int) *Segments {
	bar := Row().Gap(0).Padding(1).Radius(8)
	bar.style.tone = segmentSurface
	s := &Segments{Element: Row(bar).Gap(0)}
	for i, label := range options {
		i := i
		button := Button(label, func() {
			if s.selected != i {
				s.SetSelected(i)
				if s.onSelect != nil {
					s.onSelect(i)
				}
			}
		}).Radius(0)
		button.style.button = segmentButton
		if i == 0 || i == len(options)-1 {
			button.Radius(6)
		}
		s.buttons = append(s.buttons, button)
	}
	bar.Children(s.buttons...)
	wireButtonNavigation(s.buttons)
	if len(options) > 0 {
		s.SetSelected(selected)
	}
	return s
}

func (s *Segments) SetSelected(index int) *Segments {
	if index < -1 || index >= len(s.buttons) {
		panic("ui: segment selection outside options")
	}
	s.own().selected = index
	for i, button := range s.buttons {
		button.setFlag(flagPrimary, i == index)
		button.touch(false)
	}
	return s
}

func (s *Segments) OnSelect(fn func(int)) *Segments { s.own().onSelect = fn; return s }

// Width fits the whole segment bar to w and gives each option an equal share.
func (s *Segments) Width(w float32) *Element {
	s.Element.Width(w)
	s.children[0].Grow(1)
	for _, button := range s.buttons {
		button.Grow(1)
	}
	return s.Element
}

func wireButtonNavigation(buttons []*Element) {
	for i, button := range buttons {
		button.ownCanvas().onNavigate = func(key string) {
			n := len(buttons)
			var index int
			switch key {
			case "ArrowLeft":
				index = (i + n - 1) % n
			case "ArrowRight":
				index = (i + 1) % n
			case "Home":
				index = 0
			case "End":
				index = n - 1
			default:
				return
			}
			next := buttons[index]
			if v := button.view; v != nil && v.available(next) {
				v.focus(next)
				next.onClick()
			}
		}
	}
}

type Section struct {
	Title   string
	Content *Element
	Open    bool
}

// Accordion sections expand independently and keep their child controls alive.
func Accordion(sections ...Section) *Element {
	root := Column().Gap(0)
	for i, section := range sections {
		content := section.Content.Hidden(!section.Open)
		header := Button(section.Title, nil).Height(48)
		header.style.button, header.style.icon = accordionButton, chevronDown
		header.setFlag(flagPrimary, section.Open)
		header.OnClick(func() {
			content.Hidden(!content.has(flagHidden))
			header.setFlag(flagPrimary, !content.has(flagHidden))
			header.touch(false)
		})
		item := Column(header, content).Gap(0)
		if i < len(sections)-1 {
			item.Append(Separator())
		}
		root.Append(item)
	}
	return root
}

// Field associates a visible label with the control's label metadata.
func Field(label string, control *Element, help string) *Element {
	control.Label(label)
	children := []*Element{Text(label).FontSize(13).Bold(), control.FillWidth()}
	if help != "" {
		children = append(children, Text(help).FontSize(12).Muted())
	}
	return Column(children...).Gap(7)
}

func Form(fields ...*Element) *Element { return Column(fields...).Gap(18) }

type Breadcrumb struct {
	Label  string
	Action func()
}

func Breadcrumbs(items ...Breadcrumb) *Element {
	row := Row().Gap(8)
	for i, item := range items {
		if i > 0 {
			row.Append(Canvas(14, 14, func(p *Painter) {
				p.icon(chevronRight, 7, 7, p.theme.Muted)
			}).Label("Separator"))
		}
		if item.Action != nil {
			link := Button(item.Label, item.Action).Height(28)
			link.style.button = linkButton
			row.Append(link)
		} else {
			row.Append(Text(item.Label))
		}
	}
	return row
}

type MenuItem struct {
	Label    string
	Action   func()
	Disabled bool
}

// MenuEntry adds optional presentation to a menu action.
type MenuEntry struct {
	MenuItem
	Icon, Shortcut  string
	SeparatorBefore bool
}

func Menu(label string, items ...MenuItem) *Element {
	return menuButton(label, menuEntries(items), false)
}

func Dropdown(label string, items ...MenuItem) *Element {
	return menuButton(label, menuEntries(items), true)
}

// DropdownMenu renders a menu with optional icons, dividers and shortcut labels.
func DropdownMenu(label string, entries ...MenuEntry) *Element {
	return menuButton(label, slices.Clone(entries), true)
}

func menuEntries(items []MenuItem) []MenuEntry {
	entries := make([]MenuEntry, len(items))
	for i, item := range items {
		entries[i].MenuItem = item
	}
	return entries
}

func menuButton(label string, entries []MenuEntry, dropdown bool) *Element {
	button := Button(label, nil)
	if dropdown {
		button.style.icon = chevronDown
	}
	button.OnClick(func() {
		if button.view != nil {
			button.view.openPopup(button, entries)
		}
	})
	return button
}

// Dialog makes the detached panel passed to Document.ShowDialog. The document
// owns modal focus and Escape handling; action buttons close it explicitly.
func Dialog(title string, content *Element, actions ...*Element) *Element {
	close := iconButton(closeIcon, "Close", nil).Size(24, 24)
	close.OnClick(func() {
		if close.view != nil {
			close.view.doc.CloseDialog()
		}
	})
	header := Row(Text(title).FontSize(18).Bold().Grow(1), close).AlignItems(Start)
	// An oversized message scrolls independently of the title and actions.
	body := Box(content).FillWidth()
	body.style.grow = content.growth(false)
	children := []*Element{header, body}
	if len(actions) > 0 {
		children = append(children, Row(actions...).Justify(End))
	}
	panel := Card(children...).Width(512).Padding(24).Gap(16).Radius(10)
	panel.style.tone = dialogSurface
	return panel
}

// Markdown renders headings, tables, quotes, lists, fenced and inline code, emphasis and
// links. HTML stays literal text. Links invoke onLink only; they never open
// a browser or execute a command. Only http, https and mailto are actionable.
func Markdown(source string, onLink func(string)) *Element {
	return markdown(source, onLink, false)
}

// WrappedMarkdown lays out Markdown within the available width while keeping
// inline styles, link hit regions and the original source intact.
func WrappedMarkdown(source string, onLink func(string)) *Element {
	return markdown(source, onLink, true)
}

func markdown(source string, onLink func(string), wrap bool) *Element {
	var rows []*Element
	markdownBlocks(source, func(block markdownBlock) { rows = append(rows, block.element(onLink, wrap)) })
	return Column(rows...).Gap(9)
}

type markdownBlock struct {
	kind         byte
	depth        int
	text, prefix string
}

func (b markdownBlock) element(onLink func(string), wrap bool) *Element {
	label := Text
	if wrap {
		label = WrappedText
	}
	switch b.kind {
	case 'c':
		return Card(label(b.text).FontSize(13)).Padding(12).Radius(8)
	case 't':
		return markdownTable(b.text)
	case 's':
		return Separator()
	case ' ':
		return Box().Height(4)
	}
	spans := markdownSpans(b.text)
	var text *Element
	if !wrap && len(spans) == 1 && spans[0] == (Span{Text: spans[0].Text}) {
		text = Text(spans[0].Text)
		// Preserve the single span's top alignment, logical advance and
		// hit testing without retaining a span or an unused callback.
		text.flags |= flagPlainMarkdown
		if onLink != nil {
			text.flags |= flagMarkdownTarget
		}
	} else {
		text = RichText(spans...)
		if wrap {
			text.richWrap = &richWrap{}
		}
		if onLink != nil {
			text.OnLink(onLink)
		}
	}
	if b.kind == 'h' {
		return text.FontSize(float32(30 - b.depth*2)).Bold()
	}
	if b.prefix != "" {
		return Row(Text(b.prefix).Width(24), text.Grow(1)).AlignItems(Start)
	}
	return text
}

// markdownBlocks scans line boundaries once. The preview attaches only visible
// blocks through VirtualList, while Markdown keeps its ordinary element tree.
func markdownBlocks(source string, emit func(markdownBlock)) {
	codeStart, tableStart := -1, -1
	offset := 0
	for line := range strings.SplitSeq(source, "\n") {
		start := offset
		offset += len(line) + 1
		line = strings.TrimSuffix(line, "\r")
		trimmed := strings.TrimSpace(line)
		if tableStart >= 0 {
			if strings.HasPrefix(trimmed, "|") {
				continue
			}
			emit(markdownBlock{kind: 't', text: strings.TrimSpace(source[tableStart:start])})
			tableStart = -1
		}
		if strings.HasPrefix(trimmed, "```") {
			if codeStart >= 0 {
				end := start
				if end > codeStart {
					end--
				}
				code := strings.ReplaceAll(source[codeStart:end], "\r\n", "\n")
				emit(markdownBlock{kind: 'c', text: strings.TrimSuffix(code, "\r")})
				codeStart = -1
			} else {
				codeStart = min(offset, len(source))
			}
			continue
		}
		if codeStart >= 0 {
			continue
		}
		if strings.HasPrefix(trimmed, "|") && offset < len(source) {
			next, _, _ := strings.Cut(source[offset:], "\n")
			if isTableDivider(next) {
				tableStart = start
				continue
			}
		}
		if trimmed == "" {
			emit(markdownBlock{kind: ' '})
			continue
		}
		level := 0
		for level < len(trimmed) && level < 6 && trimmed[level] == '#' {
			level++
		}
		if level > 0 && level < len(trimmed) && trimmed[level] == ' ' {
			emit(markdownBlock{kind: 'h', depth: level, text: strings.TrimSpace(trimmed[level:])})
			continue
		}
		if trimmed == "---" || trimmed == "***" {
			emit(markdownBlock{kind: 's'})
			continue
		}
		prefix, body := "", trimmed
		if rest, ok := strings.CutPrefix(body, "> "); ok {
			prefix, body = "│", rest
		} else if rest, ok := strings.CutPrefix(body, "- [ ] "); ok {
			prefix, body = "☐", rest
		} else if len(body) >= 6 && strings.EqualFold(body[:6], "- [x] ") {
			prefix, body = "☑", body[6:]
		} else if strings.HasPrefix(body, "- ") || strings.HasPrefix(body, "* ") || strings.HasPrefix(body, "+ ") {
			prefix, body = "•", body[2:]
		} else if at := strings.Index(body, ". "); at > 0 {
			if _, err := strconv.ParseUint(body[:at], 10, 32); err == nil {
				prefix, body = body[:at+1], body[at+2:]
			}
		}
		emit(markdownBlock{text: body, prefix: prefix})
	}
	if tableStart >= 0 {
		emit(markdownBlock{kind: 't', text: strings.TrimSpace(source[tableStart:])})
	}
	if codeStart >= 0 {
		code := strings.ReplaceAll(source[codeStart:], "\r\n", "\n")
		emit(markdownBlock{kind: 'c', text: code})
	}
}

func markdownSpans(text string) []Span {
	var spans []Span
	last := 0
	var m markdownScanner
	for i := 0; i < len(text); {
		end, span, ok := m.match(text, i)
		if !ok {
			i++
			continue
		}
		if i > last {
			spans = append(spans, Span{Text: text[last:i]})
		}
		spans = append(spans, span)
		last, i = end, end
	}
	if last < len(text) {
		spans = append(spans, Span{Text: text[last:]})
	}
	return spans
}

// markdownScanner finds emphasis, inline code and links with
// leftmost-first results. Each form ends at its delimiter or a newline; caching
// the next delimiter keeps delimiter-heavy malformed input linear in size.
type markdownScanner struct{ star, underscore, tick, bracket, paren int }

func (m *markdownScanner) match(text string, i int) (int, Span, bool) {
	switch text[i] {
	case '*':
		if i+1 < len(text) && text[i+1] == '*' {
			c := nextDelimiter(text, i+2, &m.star, "*\n")
			if c > i+2 && c+1 < len(text) && text[c] == '*' && text[c+1] == '*' {
				return c + 2, Span{Text: text[i+2 : c], Bold: true}, true
			}
		}
		if i+1 < len(text) && text[i+1] != '*' {
			if end := nextDelimiter(text, i+1, &m.star, "*\n"); end > i+1 && end < len(text) && text[end] == '*' {
				return end + 1, Span{Text: text[i+1 : end], Italic: true}, true
			}
		}
	case '_':
		if end := nextDelimiter(text, i+1, &m.underscore, "_\n"); end > i+1 && end < len(text) && text[end] == '_' && (i == 0 || !asciiWord(text[i-1])) && (end+1 == len(text) || !asciiWord(text[end+1])) {
			return end + 1, Span{Text: text[i+1 : end], Italic: true}, true
		}

	case '`':
		c := nextDelimiter(text, i+1, &m.tick, "`\n")
		if c > i+1 && c < len(text) && text[c] == '`' {
			return c + 1, Span{Text: text[i+1 : c], Bold: true}, true
		}
	case '[':
		c := nextDelimiter(text, i+1, &m.bracket, "]\n")
		if c > i+1 && c+1 < len(text) && text[c] == ']' && text[c+1] == '(' {
			d := nextDelimiter(text, c+2, &m.paren, ")\n")
			if d < len(text) && text[d] == ')' {
				span := Span{Text: text[i+1 : c]}
				target := text[c+2 : d]
				if u, err := url.Parse(target); err == nil {
					switch strings.ToLower(u.Scheme) {
					case "http", "https", "mailto":
						span.Link = target
					}
				}
				return d + 1, span, true
			}
		}
	}
	return 0, Span{}, false
}

// nextDelimiter returns the first index at or after from holding one of chars,
// or len(text). Queries for one cache never move backward.
func nextDelimiter(text string, from int, cached *int, chars string) int {
	if *cached < from {
		*cached = len(text)
		if j := strings.IndexAny(text[from:], chars); j >= 0 {
			*cached = from + j
		}
	}
	return *cached
}

func asciiWord(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}

func isTableDivider(line string) bool {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "|") {
		return false
	}
	for cell := range strings.SplitSeq(strings.Trim(strings.TrimSpace(line), "|"), "|") {
		dashes := strings.Trim(strings.TrimSpace(cell), ":")
		if len(dashes) < 3 || strings.Trim(dashes, "-") != "" {
			return false
		}
	}
	return true
}

func tableCells(line string) []string {
	line = strings.TrimPrefix(strings.TrimSuffix(strings.TrimSpace(line), "|"), "|")
	var cells []string
	start := 0
	for i := 0; i < len(line); i++ {
		if line[i] == '\\' && i+1 < len(line) && line[i+1] == '|' {
			i++
			continue
		}
		if line[i] == '|' {
			cells = append(cells, strings.TrimSpace(strings.ReplaceAll(line[start:i], "\\|", "|")))
			start = i + 1
		}
	}
	return append(cells, strings.TrimSpace(strings.ReplaceAll(line[start:], "\\|", "|")))
}

func markdownTable(source string) *Element {
	header, rest, _ := strings.Cut(source, "\n")
	_, rest, hasRows := strings.Cut(rest, "\n")
	var columns []ColumnDef
	for _, name := range tableCells(header) {
		columns = append(columns, ColumnDef{Title: name})
	}
	var rows [][]string
	if hasRows {
		for line := range strings.SplitSeq(rest, "\n") {
			rows = append(rows, tableCells(line))
		}
	}
	table := Table(columns, rows)
	return table.Height(table.headerHeight() + table.rowHeight()*float32(min(8, len(rows)))).FillWidth()
}
