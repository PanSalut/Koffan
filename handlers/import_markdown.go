package handlers

import (
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Markdown import (#157). A Markdown shopping list is turned into the
// structure of a Koffan JSON export, so it goes through the same preview,
// conflict handling and import as a JSON file:
//
//	# Weekly groceries      -> list (each "#" heading starts a new list)
//	## Produce              -> section ("##" to "######")
//	- Carrots (10)          -> item with quantity 10
//	- Garlic (1 head)       -> item with the note "1 head"
//	- [x] Milk              -> item already bought
//	- Garlic (1 head) (2)   -> item with a note and a quantity
//	- Rice (brown<br>1 kg)  -> note of two lines
//
// A backslash escapes formatting characters as in CommonMark ("Cola \(Zero\)"
// keeps the brackets in the name), which is how the Markdown export writes
// names that would otherwise be read as formatting, a note or a quantity.
// Items before the first section go to the default section, and a document
// without a "#" heading becomes one list named after the file.

// MaxMarkdownQuantity matches the largest quantity the item stepper allows.
const MaxMarkdownQuantity = 999

var (
	markdownHeading     = regexp.MustCompile(`^ {0,3}(#{1,6})(?:[ \t]+(.*?))?(?:[ \t]+#+)?[ \t]*$`)
	markdownListItem    = regexp.MustCompile(`^[ \t]*(?:[-*+]|\d{1,9}[.)])[ \t]+(.*)$`)
	markdownTask        = regexp.MustCompile(`^\[([ xX])\][ \t]+(.*)$`)
	markdownBreak       = regexp.MustCompile(`^ {0,3}(?:(?:-[ \t]*){3,}|(?:\*[ \t]*){3,}|(?:_[ \t]*){3,})$`)
	markdownFence       = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})(.*)$")
	markdownLink        = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	markdownStrong      = regexp.MustCompile(`(\*\*|__)(.+?)(\*\*|__)`)
	markdownStrike      = regexp.MustCompile(`^~~(.+)~~$`)
	markdownTrailingTag = regexp.MustCompile(`^(.*?)[ \t]*\(([^()]*)\)$`)
	markdownQuantity    = regexp.MustCompile(`^\d{1,3}$`)
	markdownNumericNote = regexp.MustCompile(`^\\(\d+)$`)
	markdownLineBreak   = regexp.MustCompile(`(?i)[ \t]*<br[ \t]*/?>[ \t]*`)
)

// isMarkdownFilename reports whether an uploaded file is a Markdown file.
func isMarkdownFilename(filename string) bool {
	switch strings.ToLower(path.Ext(filename)) {
	case ".md", ".markdown":
		return true
	}
	return false
}

// markdownListName derives the list name for a document without a "#"
// heading from the uploaded file name, or uses fallback when it has none.
func markdownListName(filename, fallback string) string {
	base := path.Base(strings.ReplaceAll(filename, "\\", "/"))
	name := strings.TrimSpace(strings.TrimSuffix(base, path.Ext(base)))
	if name == "" || name == "." || name == "/" {
		return fallback
	}
	return name
}

// parseMarkdownLists parses a Markdown document into lists. Lists and
// sections without items are left out, and lists or sections that repeat a
// name (ignoring case) are merged, so the result has no empty or duplicate
// entries. Names are cut to the field limits on rune boundaries. Front matter
// and fenced code blocks are skipped, and bytes that are not valid UTF-8
// (for example a file saved as Windows-1252) are replaced, never stored.
func parseMarkdownLists(data []byte, listName, defaultSection string) []ExportList {
	text := strings.TrimPrefix(string(data), "\xef\xbb\xbf")
	text = strings.ToValidUTF8(text, string(utf8.RuneError))
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := skipMarkdownFrontMatter(strings.Split(text, "\n"))

	type section struct {
		name  string
		items []ExportItem
	}
	type list struct {
		name     string
		sections []*section
		byName   map[string]*section
	}
	// Lookups go through maps keyed by the lower-cased name, so a document
	// with many distinct headings is parsed in linear time.
	var lists []*list
	listsByName := map[string]*list{}
	var current *list
	var currentSection *section

	findList := func(name string) *list {
		key := strings.ToLower(name)
		if l, ok := listsByName[key]; ok {
			return l
		}
		l := &list{name: name, byName: map[string]*section{}}
		listsByName[key] = l
		lists = append(lists, l)
		return l
	}
	findSection := func(l *list, name string) *section {
		key := strings.ToLower(name)
		if s, ok := l.byName[key]; ok {
			return s
		}
		s := &section{name: name}
		l.byName[key] = s
		l.sections = append(l.sections, s)
		return s
	}

	// A fence closes only on the same character repeated at least as many
	// times, with nothing after it (CommonMark), so a shorter fence inside a
	// longer one stays code.
	fence := ""
	for _, line := range lines {
		if m := markdownFence.FindStringSubmatch(line); m != nil {
			if fence == "" {
				fence = m[1]
				continue
			}
			if m[1][0] == fence[0] && len(m[1]) >= len(fence) && strings.TrimSpace(m[2]) == "" {
				fence = ""
				continue
			}
		}
		if fence != "" || markdownBreak.MatchString(line) {
			continue
		}

		if m := markdownHeading.FindStringSubmatch(line); m != nil {
			name := truncateRunes(restoreMarkdownEscapes(cleanMarkdownInline(protectMarkdownEscapes(m[2]))), MaxSectionNameLength)
			if name == "" {
				continue
			}
			if len(m[1]) == 1 {
				current = findList(truncateRunes(name, MaxListNameLength))
				currentSection = nil
				continue
			}
			if current == nil {
				current = findList(truncateRunes(listName, MaxListNameLength))
			}
			currentSection = findSection(current, name)
			continue
		}

		m := markdownListItem.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		item, ok := parseMarkdownItem(m[1])
		if !ok {
			continue
		}
		if current == nil {
			current = findList(truncateRunes(listName, MaxListNameLength))
		}
		if currentSection == nil {
			currentSection = findSection(current, truncateRunes(defaultSection, MaxSectionNameLength))
		}
		currentSection.items = append(currentSection.items, item)
	}

	result := make([]ExportList, 0, len(lists))
	for _, l := range lists {
		exportList := ExportList{Name: l.name}
		for _, s := range l.sections {
			if len(s.items) > 0 {
				exportList.Sections = append(exportList.Sections, ExportSection{Name: s.name, Items: s.items})
			}
		}
		if len(exportList.Sections) > 0 {
			result = append(result, exportList)
		}
	}
	return result
}

// skipMarkdownFrontMatter drops a YAML front matter block ("---" on the first
// line up to the next "---" or "..."), which Obsidian and other editors put
// at the top of notes. Without a closing line nothing is dropped.
func skipMarkdownFrontMatter(lines []string) []string {
	if len(lines) == 0 || strings.TrimRight(lines[0], " \t") != "---" {
		return lines
	}
	for i := 1; i < len(lines); i++ {
		if end := strings.TrimRight(lines[i], " \t"); end == "---" || end == "..." {
			return lines[i+1:]
		}
	}
	return lines
}

// parseMarkdownItem reads the text of one list item: an optional task box,
// the name and an optional trailing "(...)", which is the quantity when it is
// a whole number from 1 to MaxMarkdownQuantity and the note otherwise. After a
// quantity, one more trailing "(...)" is the note ("Garlic (1 head) (2)").
func parseMarkdownItem(text string) (ExportItem, bool) {
	var item ExportItem
	text = protectMarkdownEscapes(strings.TrimSpace(text))
	if m := markdownTask.FindStringSubmatch(text); m != nil {
		item.Completed = m[1] != " "
		text = m[2]
	}
	text = cleanMarkdownInline(text)
	// Strikethrough may wrap the whole item ("~~Milk (2)~~") or only the
	// name ("~~Milk~~ (2)"), so it is checked before and after the brackets.
	if m := markdownStrike.FindStringSubmatch(text); m != nil {
		item.Completed = true
		text = strings.TrimSpace(m[1])
	}

	name := text
	if m := markdownTrailingTag.FindStringSubmatch(text); m != nil && strings.TrimSpace(m[1]) != "" {
		tag := strings.TrimSpace(m[2])
		name = strings.TrimSpace(m[1])
		if markdownQuantity.MatchString(tag) {
			if n, _ := strconv.Atoi(tag); n >= 1 && n <= MaxMarkdownQuantity {
				item.Quantity = n
				if m := markdownTrailingTag.FindStringSubmatch(name); m != nil && strings.TrimSpace(m[1]) != "" {
					item.Description = markdownNote(m[2])
					name = strings.TrimSpace(m[1])
				}
			} else {
				item.Description = tag
			}
		} else {
			item.Description = markdownNote(tag)
		}
	}

	if m := markdownStrike.FindStringSubmatch(name); m != nil {
		item.Completed = true
		name = strings.TrimSpace(m[1])
	}

	item.Name = truncateRunes(restoreMarkdownEscapes(name), MaxItemNameLength)
	// "<br>" in a note is a line break, which is how the export writes notes
	// of several lines.
	item.Description = markdownLineBreak.ReplaceAllString(item.Description, "\n")
	item.Description = truncateRunes(restoreMarkdownEscapes(item.Description), MaxDescriptionLength)
	return item, item.Name != ""
}

// markdownNote returns the note in a trailing "(...)". A backslash before a
// bare number ("Yogurt (\\7)") keeps it a note instead of the quantity, which
// is how the Markdown export writes notes that are only a number.
func markdownNote(tag string) string {
	tag = strings.TrimSpace(tag)
	if m := markdownNumericNote.FindStringSubmatch(tag); m != nil {
		return m[1]
	}
	return tag
}

// cleanMarkdownInline drops the inline Markdown people commonly use in
// shopping lists: links keep their text, bold markers and code ticks go.
func cleanMarkdownInline(text string) string {
	text = markdownLink.ReplaceAllString(text, "$1")
	text = markdownStrong.ReplaceAllString(text, "$2")
	text = strings.ReplaceAll(text, "`", "")
	return strings.Join(strings.Fields(text), " ")
}

// markdownEscapeBase is where protectMarkdownEscapes maps escaped ASCII
// punctuation: a private-use plane no list text uses, so the placeholders
// pass through the inline patterns untouched.
const markdownEscapeBase = 0xF0000

// protectMarkdownEscapes replaces each backslash-escaped ASCII punctuation
// character with a placeholder, so the patterns that read formatting, task
// boxes, notes and quantities do not see it. A backslash before any other
// character stays as it is.
func protectMarkdownEscapes(text string) string {
	if !strings.Contains(text, "\\") {
		return text
	}
	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(text); i++ {
		if text[i] == '\\' && i+1 < len(text) && isASCIIPunct(text[i+1]) {
			b.WriteRune(rune(markdownEscapeBase + int(text[i+1])))
			i++
			continue
		}
		b.WriteByte(text[i])
	}
	return b.String()
}

// restoreMarkdownEscapes turns the placeholders back into the characters.
func restoreMarkdownEscapes(text string) string {
	return strings.Map(func(r rune) rune {
		if r >= markdownEscapeBase && r < markdownEscapeBase+128 && isASCIIPunct(byte(r-markdownEscapeBase)) {
			return r - markdownEscapeBase
		}
		return r
	}, text)
}

func isASCIIPunct(c byte) bool {
	return (c >= '!' && c <= '/') || (c >= ':' && c <= '@') || (c >= '[' && c <= '`') || (c >= '{' && c <= '~')
}

// truncateRunes cuts s to at most limit bytes without splitting a character.
func truncateRunes(s string, limit int) string {
	s = strings.TrimSpace(s)
	if len(s) <= limit {
		return s
	}
	// The last character start at or before limit ends the longest prefix
	// that fits.
	cut := 0
	for i := range s {
		if i > limit {
			break
		}
		cut = i
	}
	return strings.TrimSpace(s[:cut])
}
