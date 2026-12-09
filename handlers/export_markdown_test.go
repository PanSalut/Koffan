package handlers

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"shopping-list/db"

	"github.com/gofiber/fiber/v2"
)

func TestFormatMarkdownLists(t *testing.T) {
	lists := []ExportList{
		{Name: "Weekly groceries", Sections: []ExportSection{
			{Name: "Produce", Items: []ExportItem{
				{Name: "Garlic", Description: "1 head", Quantity: 2},
				{Name: "Carrots", Quantity: 10, Completed: true},
				{Name: "Onions"},
			}},
			{Name: "Empty", Items: []ExportItem{}},
		}},
		{Name: "Party #1", Sections: []ExportSection{
			{Name: "Drinks", Items: []ExportItem{
				{Name: "Cola (Zero)", Description: "2 x 1.5 l\nchilled"},
				{Name: "*Snacks*", Uncertain: true},
				{Name: "Yogurt", Description: "7"},
			}},
		}},
	}
	want := "# Weekly groceries\n" +
		"\n## Produce\n\n" +
		"- [ ] Garlic (1 head) (2)\n" +
		"- [x] Carrots (10)\n" +
		"- [ ] Onions\n" +
		"\n## Empty\n\n" +
		"\n# Party \\#1\n" +
		"\n## Drinks\n\n" +
		"- [ ] Cola \\(Zero\\) (2 x 1.5 l<br>chilled)\n" +
		"- [ ] \\*Snacks\\*\n" +
		"- [ ] Yogurt (\\7)\n"
	if got := formatMarkdownLists(lists); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

// Every name, note, quantity and bought state survives an export and a new
// import, including text the import would otherwise read as Markdown.
func TestMarkdownExportImportsBack(t *testing.T) {
	tricky := []string{
		"Cola (Zero)", "Milk (2)", "Eggs (12) (large)", "(10)", "[x] Not bought", "[ ] Box",
		"**Bold**", "__init__", "`code`", "~~Struck~~", "~tilde", "[Link](https://example.test)",
		"![img](x.png)", `C:\path\to`, `back\\slash`, `\(already escaped\)`, "50% off * 2",
		"Size #2", "Café crème", "ŻÓŁĆ", "a_b_c", "1. Numbered", "- Dash", "+ Plus", "> Quote",
		"--- rule", "``` fence", "Trailing )", "( Leading",
	}
	var items []ExportItem
	for i, name := range tricky {
		item := ExportItem{Name: name, Completed: i%2 == 0}
		switch i % 4 {
		case 1:
			item.Description = tricky[(i+3)%len(tricky)]
		case 2:
			item.Quantity = i + 1
		case 3:
			item.Description = "note (with brackets)"
			item.Quantity = 999
		}
		items = append(items, item)
	}
	// Notes that are only a number stay notes, with or without a quantity.
	items = append(items,
		ExportItem{Name: "Rolls", Description: "7", Quantity: 3},
		ExportItem{Name: "Yogurt", Description: "7"},
		ExportItem{Name: "Flour", Description: "0"},
		ExportItem{Name: "Year", Description: "2025"},
		ExportItem{Name: "Escaped", Description: `\7`},
		// Notes of several lines, and text that looks like a line break.
		ExportItem{Name: "Lines", Description: "cold\nkeep upright"},
		ExportItem{Name: "Blank line", Description: "a\n\nb", Quantity: 2},
		ExportItem{Name: "Literal tag", Description: "use <br> and <BR/> here"},
		ExportItem{Name: "Less than", Description: "x < y"},
	)

	lists := []ExportList{
		{Name: "List (one) #", Sections: []ExportSection{
			{Name: "Section *A*", Items: items[:len(items)/2]},
			{Name: "## Section B ##", Items: items[len(items)/2:]},
		}},
		{Name: "[Second] list", Sections: []ExportSection{
			{Name: "Only", Items: []ExportItem{{Name: "Bread"}}},
		}},
	}

	got := parseMarkdownLists([]byte(formatMarkdownLists(lists)), "fallback", "General")
	if !reflect.DeepEqual(got, lists) {
		gotJSON, _ := json.MarshalIndent(got, "", "  ")
		wantJSON, _ := json.MarshalIndent(lists, "", "  ")
		t.Fatalf("round trip mismatch\ndocument:\n%s\ngot %s\nwant %s", formatMarkdownLists(lists), gotJSON, wantJSON)
	}
}

func TestParseMarkdownEscapes(t *testing.T) {
	cases := []struct {
		in   string
		want ExportItem
	}{
		{`Cola \(Zero\)`, ExportItem{Name: "Cola (Zero)"}},
		{`\[x\] Milk`, ExportItem{Name: "[x] Milk"}},
		{`\*\*Bold\*\* (2)`, ExportItem{Name: "**Bold**", Quantity: 2}},
		{`C:\path\to\file`, ExportItem{Name: `C:\path\to\file`}},
		{`Ends with \\`, ExportItem{Name: `Ends with \`}},
		{`Milk (\(2\))`, ExportItem{Name: "Milk", Description: "(2)"}},
		{`Yogurt (\7)`, ExportItem{Name: "Yogurt", Description: "7"}},
		{`Yogurt (\7) (2)`, ExportItem{Name: "Yogurt", Description: "7", Quantity: 2}},
		{`Path (C:\2024)`, ExportItem{Name: "Path", Description: `C:\2024`}},
		{`Rice (brown<br>1 kg)`, ExportItem{Name: "Rice", Description: "brown\n1 kg"}},
		{`Rice (a <BR /> b) (2)`, ExportItem{Name: "Rice", Description: "a\nb", Quantity: 2}},
		{`Tag (\<br>)`, ExportItem{Name: "Tag", Description: "<br>"}},
		{`Name<br>stays`, ExportItem{Name: "Name<br>stays"}},
	}
	for _, tc := range cases {
		got, ok := parseMarkdownItem(tc.in)
		if !ok || got != tc.want {
			t.Errorf("parseMarkdownItem(%q) = %+v, %v; want %+v", tc.in, got, ok, tc.want)
		}
	}
}

func getExport(t *testing.T, app *fiber.App, url string) (string, *http.Response) {
	t.Helper()
	resp, err := app.Test(httptest.NewRequest(http.MethodGet, url, nil), 5000)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status = %d, body = %s", url, resp.StatusCode, body)
	}
	return string(body), resp
}

type exportedRow struct {
	List, Section, Name, Description string
	Quantity                         int
	Completed                        bool
}

func storedRows(t *testing.T) []exportedRow {
	t.Helper()
	lists, err := db.GetAllLists(db.DefaultWorkspaceID)
	if err != nil {
		t.Fatalf("get lists: %v", err)
	}
	var rows []exportedRow
	for _, list := range lists {
		sections, err := db.GetSectionsByList(list.ID)
		if err != nil {
			t.Fatalf("get sections: %v", err)
		}
		for _, section := range sections {
			for _, item := range section.Items {
				rows = append(rows, exportedRow{list.Name, section.Name, item.Name, item.Description, item.Quantity, item.Completed})
			}
		}
	}
	return rows
}

func TestMarkdownExportEndpoints(t *testing.T) {
	initTestDatabase(t)
	app := fiber.New()
	app.Post("/import", ImportData)
	app.Get("/export", ExportAllData)
	app.Get("/export/list/:id", ExportSingleList)

	source := ExportData{Version: "1.0", App: "koffan", Data: ExportBody{Lists: []ExportList{
		{Name: "Weekly (shop)", Icon: "🛒", Sections: []ExportSection{
			{Name: "Produce", Items: []ExportItem{
				{Name: "Garlic", Description: "1 head", Quantity: 2},
				{Name: "Cola (Zero)", Completed: true},
			}},
			{Name: "Dairy", Items: []ExportItem{{Name: "Milk", Quantity: 3, Uncertain: true}}},
		}},
		{Name: "Party", Icon: "🎉", Sections: []ExportSection{
			{Name: "Drinks", Items: []ExportItem{{Name: "Juice", Description: "orange"}}},
		}},
	}}}
	sourceJSON, _ := json.Marshal(source)
	if resp := postImportFile(t, app, "source.json", string(sourceJSON)); resp.StatusCode != http.StatusOK {
		t.Fatalf("seed import status = %d", resp.StatusCode)
	}
	want := storedRows(t)
	if len(want) != 4 {
		t.Fatalf("seeded rows = %+v", want)
	}

	all, resp := getExport(t, app, "/export?format=markdown")
	if ct := resp.Header.Get("Content-Type"); ct != "text/markdown; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.HasPrefix(cd, `attachment; filename="koffan-export-`) || !strings.HasSuffix(cd, `.md"`) {
		t.Errorf("Content-Disposition = %q", cd)
	}
	wantDoc := "# Weekly \\(shop\\)\n\n## Produce\n\n- [ ] Garlic (1 head) (2)\n- [x] Cola \\(Zero\\)\n\n## Dairy\n\n- [ ] Milk (3)\n" +
		"\n# Party\n\n## Drinks\n\n- [ ] Juice (orange)\n"
	if all != wantDoc {
		t.Fatalf("export:\n%s\nwant:\n%s", all, wantDoc)
	}

	lists, _ := db.GetAllLists(db.DefaultWorkspaceID)
	single, resp := getExport(t, app, "/export/list/"+strconv.FormatInt(lists[1].ID, 10)+"?format=md")
	if single != "# Party\n\n## Drinks\n\n- [ ] Juice (orange)\n" {
		t.Errorf("single list export = %q", single)
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.HasPrefix(cd, `attachment; filename="koffan-Party-`) {
		t.Errorf("single Content-Disposition = %q", cd)
	}

	// The JSON export keeps every field after moving to the shared conversion,
	// with a separate show_completed per list and empty lists and sections as
	// [] rather than null.
	extra := ExportData{Version: "1.0", App: "koffan", Data: ExportBody{Lists: []ExportList{
		{Name: "Empty list", Icon: "📦", ShowCompleted: boolPtr(true), Sections: []ExportSection{}},
		{Name: "With empty section", Icon: "🧺", ShowCompleted: boolPtr(false), Sections: []ExportSection{{Name: "Nothing", Items: []ExportItem{}}}},
	}}}
	extraJSON, _ := json.Marshal(extra)
	if resp := postImportFile(t, app, "extra.json", string(extraJSON)); resp.StatusCode != http.StatusOK {
		t.Fatalf("extra import status = %d", resp.StatusCode)
	}
	jsonDoc, _ := getExport(t, app, "/export?format=json&include_templates=false&include_history=false")
	var exported struct {
		Data struct {
			Lists []json.RawMessage `json:"lists"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(jsonDoc), &exported); err != nil {
		t.Fatalf("decode JSON export: %v", err)
	}
	wantLists := []string{
		`{"name":"Weekly (shop)","icon":"🛒","is_active":false,"show_completed":true,"sections":[{"name":"Produce","items":[{"name":"Garlic","description":"1 head","completed":false,"uncertain":false,"quantity":2},{"name":"Cola (Zero)","description":"","completed":true,"uncertain":false,"quantity":0}]},{"name":"Dairy","items":[{"name":"Milk","description":"","completed":false,"uncertain":true,"quantity":3}]}]}`,
		`{"name":"Party","icon":"🎉","is_active":false,"show_completed":true,"sections":[{"name":"Drinks","items":[{"name":"Juice","description":"orange","completed":false,"uncertain":false,"quantity":0}]}]}`,
		`{"name":"Empty list","icon":"📦","is_active":false,"show_completed":true,"sections":[]}`,
		`{"name":"With empty section","icon":"🧺","is_active":false,"show_completed":false,"sections":[{"name":"Nothing","items":[]}]}`,
	}
	if len(exported.Data.Lists) != len(wantLists) {
		t.Fatalf("JSON export has %d lists: %s", len(exported.Data.Lists), jsonDoc)
	}
	for i, raw := range exported.Data.Lists {
		if string(raw) != wantLists[i] {
			t.Errorf("JSON list %d =\n%s\nwant\n%s", i, raw, wantLists[i])
		}
	}
	singleJSON, _ := getExport(t, app, "/export/list/"+strconv.FormatInt(lists[1].ID, 10))
	if !strings.Contains(singleJSON, `"lists":[`+wantLists[1]+`]`) {
		t.Errorf("single JSON export = %s", singleJSON)
	}

	// Importing the Markdown file into an empty database restores the lists.
	initTestDatabase(t)
	if resp := postImportFile(t, app, "koffan-export.md", all); resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("re-import status = %d, body = %s", resp.StatusCode, body)
	}
	if got := storedRows(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("re-imported rows = %+v\nwant %+v", got, want)
	}
}

func boolPtr(b bool) *bool { return &b }
