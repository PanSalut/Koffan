package handlers

import (
	"fmt"
	"shopping-list/db"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v2"
)

// Markdown export writes lists in the format the Markdown import reads, so a
// downloaded file imports back with the same lists, sections, items, notes,
// quantities and bought state:
//
//	# Weekly groceries
//
//	## Produce
//
//	- [ ] Garlic (1 head) (2)   -> note "1 head", quantity 2
//	- [x] Carrots (10)          -> bought, quantity 10
//
// List icons, the "uncertain" flag, templates and history are not part of the
// format; JSON stays the format for a full backup.

// markdownEscapedChars are escaped with a backslash in exported text, because
// the import would otherwise read them as formatting, a task box, a note or a
// quantity. Headings also escape "#", since a trailing run of "#" is dropped
// as a closing sequence, and notes escape "<", since "<br>" is a line break.
const markdownEscapedChars = "\\`*_[]()~"

// escapeMarkdownText escapes text for one line of the export, together with
// the extra characters of its kind of field. Runs of spaces and line breaks
// collapse to one space, as the import does.
func escapeMarkdownText(text, extra string) string {
	text = strings.Join(strings.Fields(text), " ")
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range text {
		if strings.ContainsRune(markdownEscapedChars, r) || strings.ContainsRune(extra, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// escapeMarkdownNote escapes a note, which may span several lines (it is
// edited in a text area): each line break is written as "<br>".
func escapeMarkdownNote(note string) string {
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(note, "\r\n", "\n")), "\n")
	for i, line := range lines {
		lines[i] = escapeMarkdownText(line, "<")
	}
	return strings.Join(lines, "<br>")
}

// formatMarkdownLists renders lists as a Markdown document.
func formatMarkdownLists(lists []ExportList) string {
	var b strings.Builder
	for i, list := range lists {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString("# " + escapeMarkdownText(list.Name, "#") + "\n")
		for _, section := range list.Sections {
			b.WriteString("\n## " + escapeMarkdownText(section.Name, "#") + "\n\n")
			for _, item := range section.Items {
				b.WriteString(formatMarkdownItem(item) + "\n")
			}
		}
	}
	return b.String()
}

// formatMarkdownItem renders one item as a task line: the name, then the note
// and the quantity in brackets. A note that is only a number gets a leading
// backslash, so the import does not read it as the quantity.
func formatMarkdownItem(item ExportItem) string {
	box := "[ ]"
	if item.Completed {
		box = "[x]"
	}
	line := "- " + box + " " + escapeMarkdownText(item.Name, "")
	if note := escapeMarkdownNote(item.Description); note != "" {
		if isDigits(note) {
			note = "\\" + note
		}
		line += " (" + note + ")"
	}
	if item.Quantity > 0 {
		line += " (" + strconv.Itoa(item.Quantity) + ")"
	}
	return line
}

func isDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

// exportListFromDB converts a stored list and its sections to the export
// structure shared by the JSON and Markdown exports.
func exportListFromDB(list *db.List, sections []db.Section) ExportList {
	exportList := ExportList{
		Name:          list.Name,
		Icon:          list.Icon,
		IsActive:      list.IsActive,
		ShowCompleted: &list.ShowCompleted,
		ShowPrices:    list.ShowPrices,
		Sections:      make([]ExportSection, 0, len(sections)),
	}
	for _, section := range sections {
		exportSection := ExportSection{
			Name:  section.Name,
			Items: make([]ExportItem, 0, len(section.Items)),
		}
		for _, item := range section.Items {
			exportSection.Items = append(exportSection.Items, ExportItem{
				Name:        item.Name,
				Description: item.Description,
				Completed:   item.Completed,
				Uncertain:   item.Uncertain,
				Quantity:    item.Quantity,
				Price:       item.Price,
			})
		}
		exportList.Sections = append(exportList.Sections, exportSection)
	}
	return exportList
}

func exportAllAsMarkdown(c *fiber.Ctx, lists []db.List) error {
	exportLists := make([]ExportList, 0, len(lists))
	for i := range lists {
		sections, err := db.GetSectionsByList(lists[i].ID)
		if err != nil {
			continue
		}
		exportLists = append(exportLists, exportListFromDB(&lists[i], sections))
	}
	filename := fmt.Sprintf("koffan-export-%s.md", time.Now().Format("2006-01-02"))
	return sendMarkdown(c, filename, exportLists)
}

func exportListAsMarkdown(c *fiber.Ctx, list *db.List, sections []db.Section) error {
	filename := fmt.Sprintf("koffan-%s-%s.md", sanitizeFilename(list.Name), time.Now().Format("2006-01-02"))
	return sendMarkdown(c, filename, []ExportList{exportListFromDB(list, sections)})
}

func sendMarkdown(c *fiber.Ctx, filename string, lists []ExportList) error {
	c.Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", filename))
	c.Set("Content-Type", "text/markdown; charset=utf-8")
	return c.SendString(formatMarkdownLists(lists))
}
