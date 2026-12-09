package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"shopping-list/db"

	"github.com/gofiber/fiber/v2"
)

func TestParseMarkdownLists(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []ExportList
	}{
		{
			name: "example from the issue",
			in: "# Weekly groceries\n\n## Produce\n- Onions\n- Garlic (1 head)\n- Carrots (10)\n\n" +
				"## Meat & fish\n- Ground beef (800g)\n- Salmon fillets\n",
			want: []ExportList{{Name: "Weekly groceries", Sections: []ExportSection{
				{Name: "Produce", Items: []ExportItem{{Name: "Onions"}, {Name: "Garlic", Description: "1 head"}, {Name: "Carrots", Quantity: 10}}},
				{Name: "Meat & fish", Items: []ExportItem{{Name: "Ground beef", Description: "800g"}, {Name: "Salmon fillets"}}},
			}}},
		},
		{
			name: "no headings uses the file name and the default section",
			in:   "* Milk\n+ Bread\n1. Eggs (12)\n",
			want: []ExportList{{Name: "groceries", Sections: []ExportSection{
				{Name: "General", Items: []ExportItem{{Name: "Milk"}, {Name: "Bread"}, {Name: "Eggs", Quantity: 12}}},
			}}},
		},
		{
			name: "items before the first section go to the default section",
			in:   "# Party\n- Ice\n## Drinks\n- Cola (2)\n",
			want: []ExportList{{Name: "Party", Sections: []ExportSection{
				{Name: "General", Items: []ExportItem{{Name: "Ice"}}},
				{Name: "Drinks", Items: []ExportItem{{Name: "Cola", Quantity: 2}}},
			}}},
		},
		{
			name: "task boxes and strikethrough mark items bought",
			in:   "## Dairy\n- [x] Milk\n- [X] Butter\n- [ ] Cheese (2)\n- ~~Yoghurt~~\n",
			want: []ExportList{{Name: "groceries", Sections: []ExportSection{
				{Name: "Dairy", Items: []ExportItem{{Name: "Milk", Completed: true}, {Name: "Butter", Completed: true}, {Name: "Cheese", Quantity: 2}, {Name: "Yoghurt", Completed: true}}},
			}}},
		},
		{
			name: "only whole numbers from 1 to 999 are quantities, a note may come before one",
			in:   "- Rolls (2025)\n- Flour (0)\n- Rice (1.5 kg)\n- Milk (2%) (3)\n- (10)\n",
			want: []ExportList{{Name: "groceries", Sections: []ExportSection{
				{Name: "General", Items: []ExportItem{
					{Name: "Rolls", Description: "2025"}, {Name: "Flour", Description: "0"}, {Name: "Rice", Description: "1.5 kg"},
					{Name: "Milk", Description: "2%", Quantity: 3}, {Name: "(10)"},
				}},
			}}},
		},
		{
			name: "repeated names merge and empty parts are left out",
			in:   "# Shop\n## Fruit\n- Apples\n## Notes\nBuy before Friday.\n## fruit\n- Pears\n# shop\n## Bakery\n- Bread\n# Empty\n## Nothing here\n",
			want: []ExportList{{Name: "Shop", Sections: []ExportSection{
				{Name: "Fruit", Items: []ExportItem{{Name: "Apples"}, {Name: "Pears"}}},
				{Name: "Bakery", Items: []ExportItem{{Name: "Bread"}}},
			}}},
		},
		{
			name: "code, rules, paragraphs and inline markup",
			in: "\xef\xbb\xbf# List #\r\n\r\nSome text\r\n```\n- not an item\n```\n---\n* * *\n" +
				"## **Pantry** ##\n- [Pasta](https://example.test) (3)\n- `Salt`\n  - Pepper\n#hashtag\n",
			want: []ExportList{{Name: "List", Sections: []ExportSection{
				{Name: "Pantry", Items: []ExportItem{{Name: "Pasta", Quantity: 3}, {Name: "Salt"}, {Name: "Pepper"}}},
			}}},
		},
		{
			name: "front matter is skipped",
			in:   "---\ntags:\n  - shopping\ntitle: Groceries\n---\n# Groceries\n- Milk\n",
			want: []ExportList{{Name: "Groceries", Sections: []ExportSection{
				{Name: "General", Items: []ExportItem{{Name: "Milk"}}},
			}}},
		},
		{
			name: "a shorter fence inside a longer one stays code",
			in:   "````md\n```\n- not an item\n```\n- still code\n````\n- Bread\n~~~\n- code\n```\n- code too\n~~~\n",
			want: []ExportList{{Name: "groceries", Sections: []ExportSection{
				{Name: "General", Items: []ExportItem{{Name: "Bread"}}},
			}}},
		},
		{
			name: "strikethrough around the name or the whole item keeps the quantity",
			in:   "- ~~Milk~~ (2)\n- ~~Eggs (12)~~\n- ~~Flour~~ (1 kg)\n",
			want: []ExportList{{Name: "groceries", Sections: []ExportSection{
				{Name: "General", Items: []ExportItem{
					{Name: "Milk", Quantity: 2, Completed: true}, {Name: "Eggs", Quantity: 12, Completed: true},
					{Name: "Flour", Description: "1 kg", Completed: true},
				}},
			}}},
		},
		{
			name: "invalid UTF-8 is replaced",
			in:   "- Caf\xe9\n",
			want: []ExportList{{Name: "groceries", Sections: []ExportSection{
				{Name: "General", Items: []ExportItem{{Name: "Caf\uFFFD"}}},
			}}},
		},
		{
			name: "nothing to import",
			in:   "# Title\n\nJust a paragraph.\n",
			want: []ExportList{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseMarkdownLists([]byte(tt.in), "groceries", "General")
			if !reflect.DeepEqual(got, tt.want) {
				gotJSON, _ := json.MarshalIndent(got, "", "  ")
				wantJSON, _ := json.MarshalIndent(tt.want, "", "  ")
				t.Fatalf("got %s\nwant %s", gotJSON, wantJSON)
			}
		})
	}
}

func TestParseMarkdownListsCutsLongNamesOnCharacters(t *testing.T) {
	// One ASCII byte first, then two-byte characters: the limits (200 and
	// 500 bytes) fall in the middle of a character, so a plain byte slice
	// would leave invalid UTF-8.
	name := "a" + strings.Repeat("ż", MaxItemNameLength)
	note := "a" + strings.Repeat("ą", MaxDescriptionLength)
	lists := parseMarkdownLists([]byte("- "+name+" ("+note+")\n"), "x", "General")
	item := lists[0].Sections[0].Items[0]
	if want := "a" + strings.Repeat("ż", (MaxItemNameLength-1)/2); item.Name != want {
		t.Fatalf("name has %d bytes, valid UTF-8 = %v, want %d bytes", len(item.Name), utf8.ValidString(item.Name), len(want))
	}
	if want := "a" + strings.Repeat("ą", (MaxDescriptionLength-1)/2); item.Description != want {
		t.Fatalf("description has %d bytes, valid UTF-8 = %v, want %d bytes", len(item.Description), utf8.ValidString(item.Description), len(want))
	}
}

func TestParseMarkdownListsManyHeadingsStaysFast(t *testing.T) {
	var doc strings.Builder
	for i := 0; i < 100000; i++ {
		fmt.Fprintf(&doc, "## S%d\n", i)
	}
	doc.WriteString("- Milk\n")
	start := time.Now()
	lists := parseMarkdownLists([]byte(doc.String()), "x", "General")
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("parsing 100000 headings took %v", elapsed)
	}
	if len(lists) != 1 || len(lists[0].Sections) != 1 || lists[0].Sections[0].Name != "S99999" {
		t.Fatalf("lists = %+v", lists)
	}
}

func TestFindUniqueNameStaysWithinTheLimit(t *testing.T) {
	long := strings.Repeat("x", MaxListNameLength)
	existing := map[string]int64{strings.ToLower(long): 1}
	got := findUniqueName(long, "copy", existing)
	if len(got) > MaxListNameLength || !strings.HasSuffix(got, " (copy)") {
		t.Fatalf("findUniqueName = %q (%d bytes)", got, len(got))
	}
}

func TestMarkdownListName(t *testing.T) {
	for in, want := range map[string]string{
		"Weekly groceries.md":   "Weekly groceries",
		"C:\\Notes\\Party.MD":   "Party",
		"lists/basics.markdown": "basics",
		".md":                   "Pasted list",
		"":                      "Pasted list",
	} {
		if got := markdownListName(in, "Pasted list"); got != want {
			t.Errorf("markdownListName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMarkdownImportPreviewAndImport(t *testing.T) {
	initTestDatabase(t)
	app := fiber.New()
	app.Post("/import/preview", PreviewImport)
	app.Post("/import", ImportData)

	doc := "# Weekly groceries\n\n## Produce\n- Garlic (1 head)\n- Carrots (10)\n\n## Dairy\n- [x] Milk\n"

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, _ := writer.CreateFormFile("file", "weekly.md")
	io.WriteString(part, doc)
	writer.Close()
	req := httptest.NewRequest(http.MethodPost, "/import/preview", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	resp, err := app.Test(req, 2000)
	if err != nil {
		t.Fatalf("preview request: %v", err)
	}
	var preview ImportPreviewResponse
	if err := json.NewDecoder(resp.Body).Decode(&preview); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	resp.Body.Close()
	if !preview.Valid || preview.Format != "markdown" || preview.ListsCount != 1 || preview.ItemsCount != 3 ||
		len(preview.Lists) != 1 || preview.Lists[0].Name != "Weekly groceries" || preview.Lists[0].Sections != 2 {
		t.Fatalf("preview = %+v", preview)
	}

	resp = postImportFile(t, app, "weekly.md", doc)
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("import status = %d, body = %s", resp.StatusCode, b)
	}
	resp.Body.Close()

	lists, err := db.GetAllLists(db.DefaultWorkspaceID)
	if err != nil || len(lists) != 1 || lists[0].Name != "Weekly groceries" {
		t.Fatalf("lists = %+v, err = %v", lists, err)
	}
	sections, err := db.GetSectionsByList(lists[0].ID)
	if err != nil || len(sections) != 2 {
		t.Fatalf("sections = %+v, err = %v", sections, err)
	}
	type row struct {
		Section, Name, Description string
		Quantity                   int
		Completed                  bool
	}
	var got []row
	for _, section := range sections {
		for _, item := range section.Items {
			got = append(got, row{section.Name, item.Name, item.Description, item.Quantity, item.Completed})
		}
	}
	want := []row{
		{"Produce", "Garlic", "1 head", 0, false},
		{"Produce", "Carrots", "", 10, false},
		{"Dairy", "Milk", "", 0, true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("items = %+v, want %+v", got, want)
	}

	// With Copy, a list created earlier in the same import reserves its
	// name: "Weekly groceries (copy)" first, then a copy of the existing list.
	resp = postImportFileWithResolution(t, app, "copies.md",
		"# Weekly groceries (copy)\n- Bread\n# Weekly groceries\n- Eggs\n", "copy")
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("copy import status = %d, body = %s", resp.StatusCode, b)
	}
	resp.Body.Close()
	lists, _ = db.GetAllLists(db.DefaultWorkspaceID)
	names := map[string]int{}
	for _, l := range lists {
		names[l.Name]++
	}
	if len(lists) != 3 || names["Weekly groceries"] != 1 || names["Weekly groceries (copy)"] != 1 || names["Weekly groceries (copy 2)"] != 1 {
		t.Fatalf("list names after Copy import = %v", names)
	}

	// A document without items is rejected instead of importing nothing.
	resp = postImportFile(t, app, "empty.md", "# Title\n\nNo items here.\n")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty import status = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()
}
