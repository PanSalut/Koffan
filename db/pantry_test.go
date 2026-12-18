package db

import (
	"path/filepath"
	"testing"
	"time"
)

func initPantryDB(t *testing.T) {
	t.Helper()
	t.Setenv("DB_PATH", filepath.Join(t.TempDir(), "pantry.db"))
	Init()
	t.Cleanup(Close)
}

func TestPantryStatus(t *testing.T) {
	today := time.Date(2026, 12, 14, 18, 30, 0, 0, time.Local)
	cases := []struct {
		available int
		expires   string
		want      string
		days      int
	}{
		{0, "2027-01-01", PantryEmpty, 18},
		{0, "2026-12-01", PantryEmpty, -13}, // ran out beats expired
		{2, "2026-12-13", PantryExpired, -1},
		{2, "2026-12-14", PantrySoon, 0},
		{2, "2026-12-17", PantrySoon, 3},
		{2, "2026-12-18", PantryOK, 4},
	}
	for _, c := range cases {
		p := PantryItem{AvailableQuantity: c.available, ExpiresOn: c.expires}
		if got := p.Status(today, 3); got != c.want {
			t.Errorf("%d left, expires %s: status %q, want %q", c.available, c.expires, got, c.want)
		}
		if got := p.DaysLeft(today); got != c.days {
			t.Errorf("expires %s: %d days left, want %d", c.expires, got, c.days)
		}
	}
	// A day with a DST change in between still counts as whole days.
	bucharest, err := time.LoadLocation("Europe/Bucharest")
	if err == nil {
		march := time.Date(2026, 3, 28, 23, 0, 0, 0, bucharest)
		if got := (PantryItem{ExpiresOn: "2026-03-30"}).DaysLeft(march); got != 2 {
			t.Errorf("across DST: %d days, want 2", got)
		}
	}
}

func TestPantryAddRestockUseAndScope(t *testing.T) {
	initPantryDB(t)
	owner, err := CreateUser("owner", "Owner", "correct horse battery", false)
	if err != nil {
		t.Fatal(err)
	}
	other, err := CreateWorkspace("Other", "", owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	milk, restocked, err := AddPantryItem(DefaultWorkspaceID, "ana", "Milk", 2, "2026-12-20")
	if err != nil || restocked {
		t.Fatalf("add: %v restocked=%v", err, restocked)
	}
	if len(milk.ID) != 36 || milk.HistoricQuantity != 2 || milk.AvailableQuantity != 2 || milk.Holder != "ana" {
		t.Fatalf("new item = %+v", milk)
	}

	// Using more than is left stops at zero.
	if milk, err = UsePantryItem(milk.ID, 5); err != nil || milk.AvailableQuantity != 0 || milk.HistoricQuantity != 2 {
		t.Fatalf("use: %+v %v", milk, err)
	}
	if err := SetPantryDismissed(milk.ID, true); err != nil {
		t.Fatal(err)
	}

	// Same product, other case: restock the same row and bring the suggestion back.
	again, restocked, err := AddPantryItem(DefaultWorkspaceID, "bob", "MILK", 3, "2027-01-05")
	if err != nil || !restocked || again.ID != milk.ID {
		t.Fatalf("restock: %+v restocked=%v err=%v", again, restocked, err)
	}
	if again.HistoricQuantity != 5 || again.AvailableQuantity != 3 || again.ExpiresOn != "2027-01-05" || again.Dismissed || again.Holder != "ana" {
		t.Fatalf("restocked item = %+v", again)
	}

	// Another workspace has its own Milk.
	theirs, restocked, err := AddPantryItem(other.ID, "", "milk", 1, "2026-12-15")
	if err != nil || restocked || theirs.ID == milk.ID {
		t.Fatalf("other workspace: %+v restocked=%v err=%v", theirs, restocked, err)
	}
	if WorkspaceOfPantryItem(theirs.ID) != other.ID || WorkspaceOfPantryItem(milk.ID) != DefaultWorkspaceID || WorkspaceOfPantryItem("nope") != 0 {
		t.Fatal("WorkspaceOfPantryItem is wrong")
	}

	if _, _, err := AddPantryItem(DefaultWorkspaceID, "ana", "Eggs", 10, "2026-12-16"); err != nil {
		t.Fatal(err)
	}
	items, err := GetPantryItems(DefaultWorkspaceID)
	if err != nil || len(items) != 2 || items[0].Name != "Eggs" || items[1].Name != "Milk" {
		t.Fatalf("items (soonest first) = %+v %v", items, err)
	}

	// Clearing a workspace and deleting one remove its pantry.
	if err := ClearWorkspaceData(DefaultWorkspaceID); err != nil {
		t.Fatal(err)
	}
	if items, _ := GetPantryItems(DefaultWorkspaceID); len(items) != 0 {
		t.Fatalf("after clear: %+v", items)
	}
	if err := DeleteWorkspace(other.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := GetPantryItem(theirs.ID); err != ErrPantryNotFound {
		t.Fatalf("after workspace delete: %v", err)
	}
}
