package handlers

import (
	"io"
	"net/http"
	"net/http/httptest"
	"shopping-list/db"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v2"
)

func TestCSVPriceParsing(t *testing.T) {
	for value, want := range map[string]int{
		"": 0, "2.49": 249, "2,49": 249, " 3 ": 300, "0.5": 50,
		"-1": 0, "abc": 0, "2.499": 0, "1,234.56": 0, "1000000": 0, "99999999999999999999": 0,
	} {
		if got := parseCSVPrice(value); got != want {
			t.Errorf("parseCSVPrice(%q) = %d, want %d", value, got, want)
		}
	}
	for _, price := range []int{1, 50, 249, db.MaxItemPrice} {
		if got := parseCSVPrice(formatCSVPrice(price)); got != price {
			t.Errorf("price %d reads back as %d", price, got)
		}
	}
}

// Prices survive a JSON and a CSV export followed by an import as a copy.
func TestPriceExportImportRoundTrip(t *testing.T) {
	for _, format := range []string{"json", "csv"} {
		t.Run(format, func(t *testing.T) {
			initTestDatabase(t)
			list, err := db.CreateList(db.DefaultWorkspaceID, "Weekly", "")
			if err != nil {
				t.Fatal(err)
			}
			if list, err = db.SetListShowPrices(list.ID, true); err != nil || !list.ShowPrices {
				t.Fatalf("list = %#v, %v; want prices shown", list, err)
			}
			section, err := db.CreateSectionForList(list.ID, "Dairy")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.CreateItem(section.ID, "Milk", "", 2, 249); err != nil {
				t.Fatal(err)
			}
			app := fiber.New()
			app.Get("/export", ExportAllData)
			app.Post("/import", ImportData)
			resp, err := app.Test(httptest.NewRequest(http.MethodGet, "/export?format="+format, nil))
			if err != nil {
				t.Fatal(err)
			}
			data, _ := io.ReadAll(resp.Body)
			if err := db.DeleteList(list.ID); err != nil {
				t.Fatal(err)
			}
			resp = postImportFile(t, app, "prices."+format, strings.TrimPrefix(string(data), "\ufeff"))
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				body, _ := io.ReadAll(resp.Body)
				t.Fatalf("import status = %d, body = %s", resp.StatusCode, body)
			}
			snapshot, err := db.GetOfflineSnapshot(db.DefaultWorkspaceID)
			if err != nil || len(snapshot.Items) != 1 || snapshot.Items[0].Price != 249 || snapshot.Items[0].Quantity != 2 {
				t.Fatalf("items after import = %#v, %v", snapshot.Items, err)
			}
			// CSV has no list settings.
			if snapshot.Lists[0].ShowPrices != (format == "json") {
				t.Fatalf("show_prices after %s import = %v", format, snapshot.Lists[0].ShowPrices)
			}
		})
	}
}
