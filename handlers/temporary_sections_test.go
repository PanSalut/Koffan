package handlers

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"shopping-list/db"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v2"
)

func TestTemporarySectionExportRoundTrip(t *testing.T) {
	for _, format := range []string{"json", "csv"} {
		t.Run(format, func(t *testing.T) {
			initTestDatabase(t)
			app := fiber.New()
			app.Get("/export", ExportAllData)
			app.Get("/export/list/:id", ExportSingleList)
			app.Get("/sections/list", GetSectionsListForModal)
			app.Post("/import", ImportData)
			get := func(path string) string {
				t.Helper()
				response, err := app.Test(httptest.NewRequest(http.MethodGet, path, nil))
				if err != nil {
					t.Fatal(err)
				}
				defer response.Body.Close()
				body, err := io.ReadAll(response.Body)
				if err != nil || response.StatusCode != 200 {
					t.Fatalf("%s: %s %v", path, body, err)
				}
				return string(body)
			}
			list, err := db.CreateList(db.DefaultWorkspaceID, "Weekly", "")
			if err != nil {
				t.Fatal(err)
			}
			real, err := db.CreateSectionForList(list.ID, list.Name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.CreateItem(real.ID, "Bread", "", 1); err != nil {
				t.Fatal(err)
			}
			if csv := get("/export?format=csv"); strings.Contains(csv, "section_is_temporary") {
				t.Fatalf("ordinary CSV format changed: %s", csv)
			}
			if _, err := db.CreateList(db.DefaultWorkspaceID, "Empty", ""); err != nil {
				t.Fatal(err)
			}
			tx, err := db.DB.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			temporary, err := db.GetOrCreateTemporarySectionTx(tx, list.ID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.CreateItemTx(tx, temporary, "Milk", "Fresh", 2, 0); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if err := db.SaveItemHistory(db.DefaultWorkspaceID, "Milk", temporary); err != nil {
				t.Fatal(err)
			}
			options := get(fmt.Sprintf("/sections/list?format=json&list_id=%d", list.ID))
			if strings.Count(options, list.Name) != 1 || !strings.Contains(options, fmt.Sprintf("\"id\":%d", real.ID)) {
				t.Fatalf("temporary section offered in options: %s", options)
			}
			if body := get(fmt.Sprintf("/export/list/%d?format=%s", list.ID, format)); !strings.Contains(body, "is_temporary") {
				t.Fatalf("single-list export lacks marker: %s", body)
			}
			file := get("/export?format=" + format)
			response := postImportFileWithResolution(t, app, "copy."+format, file, "copy")
			defer response.Body.Close()
			if response.StatusCode != 200 {
				body, _ := io.ReadAll(response.Body)
				t.Fatalf("import failed: %s", body)
			}
			lists, err := db.GetAllLists(db.DefaultWorkspaceID)
			if err != nil || len(lists) != 4 {
				t.Fatalf("unexpected lists: %v %v", lists, err)
			}
			for _, l := range lists {
				sections, err := db.GetSectionsByList(l.ID)
				if err != nil {
					t.Fatal(err)
				}
				if strings.HasPrefix(l.Name, "Empty") {
					if len(sections) != 0 {
						t.Fatalf("empty list gained a section: %v", sections)
					}
					continue
				}
				if len(sections) != 2 || !sections[0].IsTemporary || sections[0].Name != l.Name || len(sections[0].Items) != 1 || sections[0].Items[0].Name != "Milk" ||
					sections[1].IsTemporary || sections[1].Name != "Weekly" || len(sections[1].Items) != 1 || sections[1].Items[0].Name != "Bread" {
					t.Fatalf("unexpected restored sections in %s: %+v", l.Name, sections)
				}
			}
		})
	}
}
