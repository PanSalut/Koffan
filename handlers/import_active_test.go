package handlers

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"shopping-list/db"

	"github.com/gofiber/fiber/v2"
)

// An export always marks one list active. Importing it next to an active list
// must leave exactly one: "Delete bought items" works on every active list, so
// two would delete bought items from a list nobody was looking at.
func TestImportKeepsOneActiveList(t *testing.T) {
	initTestDatabase(t)
	app := fiber.New()
	app.Post("/import", ImportData)
	app.Post("/items/delete-completed", DeleteCompletedItems)

	home, err := db.CreateList(db.DefaultWorkspaceID, "Home", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetActiveList(home.ID); err != nil {
		t.Fatal(err)
	}
	section, err := db.CreateSectionForList(home.ID, "General")
	if err != nil {
		t.Fatal(err)
	}
	bought, err := db.CreateItem(section.ID, "Soap", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.SetItemCompleted(bought.ID, true); err != nil {
		t.Fatal(err)
	}

	resp := postImportFile(t, app, "backup.json", `{"version":"1.0","app":"koffan","data":{"lists":[
		{"name":"Weekly","is_active":true,"sections":[{"name":"General","items":[{"name":"Milk","completed":true}]}]}]}}`)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("import: %d %s", resp.StatusCode, body)
	}
	var active []string
	lists, _ := db.GetAllLists(db.DefaultWorkspaceID)
	for _, list := range lists {
		if list.IsActive {
			active = append(active, list.Name)
		}
	}
	if len(active) != 1 || active[0] != "Weekly" {
		t.Fatalf("active lists after import = %v, want [Weekly]", active)
	}

	resp, err = app.Test(httptest.NewRequest("POST", "/items/delete-completed", nil))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if _, err := db.GetItemByID(bought.ID); err != nil {
		t.Fatal("deleting bought items in Weekly also deleted them from Home")
	}
}

// Import cuts names that are too long, and must not cut a character in half.
func TestImportCutsLongNamesOnACharacter(t *testing.T) {
	initTestDatabase(t)
	app := fiber.New()
	app.Post("/import", ImportData)

	long := strings.Repeat("a", MaxItemNameLength-1) + "ăăă" // "ă" is 2 bytes and straddles the limit
	resp := postImportFile(t, app, "long.csv", "list_name,list_icon,section_name,item_name,item_description,item_completed,item_uncertain,item_quantity\n"+
		"Weekly,,General,"+long+",,false,false,1\n")
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("import: %d", resp.StatusCode)
	}
	snapshot, err := db.GetOfflineSnapshot(db.DefaultWorkspaceID)
	if err != nil || len(snapshot.Items) != 1 {
		t.Fatalf("items = %+v, %v", snapshot.Items, err)
	}
	name := snapshot.Items[0].Name
	if !utf8.ValidString(name) || len(name) > MaxItemNameLength {
		t.Fatalf("name is %d bytes, valid UTF-8: %v", len(name), utf8.ValidString(name))
	}
}
