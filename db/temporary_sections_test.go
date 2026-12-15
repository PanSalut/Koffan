package db

import (
	"reflect"
	"testing"

	"github.com/google/uuid"
)

func TestTemporarySectionMigrationPreservesLegacyNamesakes(t *testing.T) {
	initOfflineDatabase(t)
	// Recreate the 1.0.8 section schema, including the previous item move trigger.
	if _, err := DB.Exec(`
		DROP INDEX idx_sections_temporary;
		DROP TRIGGER temporary_section_rename;
		DROP TRIGGER temporary_section_after_delete;
		DROP TRIGGER temporary_section_after_move;
		DROP TRIGGER history_section_on_move_to_real;
		ALTER TABLE sections DROP COLUMN is_temporary;
		CREATE TRIGGER history_section_on_item_move AFTER UPDATE OF section_id ON items
		BEGIN UPDATE item_history SET last_section_id = NEW.section_id WHERE name = NEW.name; END;
		INSERT INTO lists(id, name, sort_order) VALUES (10, 'Market', 0);
		INSERT INTO sections(id, list_id, name, sort_order) VALUES (20, 10, 'Market', 0);
		INSERT INTO items(id, section_id, name, sort_order) VALUES (30, 20, 'Apples', 0);
	`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		Close()
		Init()
	}
	if _, err := UpdateList(10, "Weekend", ""); err != nil {
		t.Fatal(err)
	}
	section, err := GetSectionByID(20)
	if err != nil || section.IsTemporary || section.Name != "Market" || len(section.Items) != 1 || section.Items[0].ID != 30 {
		t.Fatalf("migration changed existing data: %+v %v", section, err)
	}
	if err := DeleteItem(30); err != nil {
		t.Fatal(err)
	}
	if _, err := GetSectionByID(20); err != nil {
		t.Fatalf("ordinary empty section was removed: %v", err)
	}
}

func TestUnassignedItemsFollowListUntilLastRemoval(t *testing.T) {
	initOfflineDatabase(t)
	client := uuid.NewString()
	request := OfflineSyncRequest{ClientID: client, Operations: []OfflineOperation{
		offlineOperation("list", "create", -1, map[string]interface{}{"name": "Weekly"}),
		offlineOperation("item", "create", -2, map[string]interface{}{"name": "Milk", "list_id": -1, "completed": true}),
		offlineOperation("item", "create", -3, map[string]interface{}{"name": "Rice", "list_id": -1, "quantity": 2}),
	}}
	first, err := ApplyOfflineSync(DefaultWorkspaceID, request, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := first.Snapshot
	if len(s.Sections) != 1 || !s.Sections[0].IsTemporary || s.Sections[0].Name != "Weekly" || len(s.Items) != 2 ||
		s.Items[0].SectionID != s.Sections[0].ID || s.Items[1].SectionID != s.Sections[0].ID || s.Items[1].Quantity != 2 {
		t.Fatalf("unexpected first sync: %+v", s)
	}
	second, err := ApplyOfflineSync(DefaultWorkspaceID, request, nil)
	if err != nil || second.Changed || !reflect.DeepEqual(s, second.Snapshot) {
		t.Fatalf("replayed request changed the list: %+v %v", second, err)
	}
	listID := first.Results[0].ServerID
	genuine, err := CreateSectionForList(listID, "Weekly")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateList(listID, "Weekend", ""); err != nil {
		t.Fatal(err)
	}
	if err := DeleteItem(first.Results[2].ServerID); err != nil {
		t.Fatal(err)
	}
	sections, err := GetSectionsByList(listID)
	if err != nil || len(sections) != 2 || !sections[0].IsTemporary || sections[0].Name != "Weekend" ||
		len(sections[0].Items) != 1 || !sections[0].Items[0].Completed || sections[1].Name != "Weekly" || sections[1].IsTemporary {
		t.Fatalf("checked item or namesake lost: %+v %v", sections, err)
	}
	// The previous list name must not be suggested as an aisle, even after deletion.
	for _, name := range []string{"Milk", "Rice"} {
		history, err := GetItemSuggestions(DefaultWorkspaceID, name, 10)
		if err != nil || len(history) != 1 || history[0].LastSectionID != 0 || history[0].LastSectionName != "" || history[0].UsageCount != 1 {
			t.Fatalf("temporary section leaked into history: %+v %v", history, err)
		}
	}
	afterMove, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: client, Operations: []OfflineOperation{
		offlineOperation("item", "update", -2, map[string]interface{}{"section_id": genuine.ID}),
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(afterMove.Snapshot.Sections) != 1 || afterMove.Snapshot.Sections[0].ID != genuine.ID || len(afterMove.Snapshot.Items) != 1 {
		t.Fatalf("moving the last item did not retire only its temporary section: %+v", afterMove.Snapshot)
	}
	history, err := GetItemSuggestions(DefaultWorkspaceID, "Milk", 10)
	if err != nil || len(history) != 1 || history[0].LastSectionID != genuine.ID || history[0].LastSectionName != "Weekly" {
		t.Fatalf("move into real section not learned: %+v %v", history, err)
	}
	// An older client can submit a queued unassigned item after the list was organized.
	late, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: uuid.NewString(), Operations: []OfflineOperation{
		offlineOperation("item", "create", -1, map[string]interface{}{"name": "Late", "list_id": listID}),
	}}, nil)
	if err != nil || len(late.Snapshot.Sections) != 2 || !late.Snapshot.Sections[0].IsTemporary {
		t.Fatalf("late item: %+v %v", late, err)
	}
	if err := DeleteItem(late.Results[0].ServerID); err != nil {
		t.Fatal(err)
	}
	retry, err := ApplyOfflineSync(DefaultWorkspaceID, request, nil)
	if err != nil || retry.Changed || len(retry.Snapshot.Sections) != 1 || retry.Snapshot.Sections[0].ID != genuine.ID {
		t.Fatalf("replaying an old receipt resurrected the temporary section: %+v %v", retry, err)
	}
}

func TestUnassignedItemRequiresOneOwnedDestination(t *testing.T) {
	initOfflineDatabase(t)
	other := newHousehold(t, "other")
	list, err := CreateList(DefaultWorkspaceID, "Home", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		op       OfflineOperation
		conflict bool
	}{
		{offlineOperation("item", "create", -1, map[string]interface{}{"name": "Milk", "list_id": other.list.ID}), true},
		{offlineOperation("item", "create", -1, map[string]interface{}{"name": "Milk", "list_id": -999}), true},
		{offlineOperation("item", "create", -1, map[string]interface{}{"name": "Milk", "list_id": list.ID, "section_id": 2}), false},
		{offlineOperation("item", "update", 1, map[string]interface{}{"list_id": list.ID}), false},
		{offlineOperation("section", "create", -2, map[string]interface{}{"name": "Fake", "list_id": list.ID, "is_temporary": true}), false},
	} {
		_, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: uuid.NewString(), Operations: []OfflineOperation{
			offlineOperation("item", "create", -3, map[string]interface{}{"name": "Rollback", "list_id": list.ID}), tc.op,
		}}, nil)
		requireOfflineError(t, err, tc.conflict, tc.op.ID)
	}
	if sections, err := GetSectionsByList(list.ID); err != nil || len(sections) != 0 {
		t.Fatalf("invalid batch left a placeholder: %+v %v", sections, err)
	}
}

func TestConcurrentUnassignedAddsShareOneSection(t *testing.T) {
	initOfflineDatabase(t)
	list, err := CreateList(DefaultWorkspaceID, "Groceries", "")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	for _, name := range []string{"Milk", "Bread"} {
		go func() {
			_, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: uuid.NewString(), Operations: []OfflineOperation{
				offlineOperation("item", "create", -1, map[string]interface{}{"name": name, "list_id": list.ID, "completed": true}),
			}}, nil)
			done <- err
		}()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if sections, err := GetSectionsByList(list.ID); err != nil || len(sections) != 1 || !sections[0].IsTemporary || len(sections[0].Items) != 2 {
		t.Fatalf("concurrent saves: %+v %v", sections, err)
	}
	if err := SetActiveList(list.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := DeleteCompletedItems(DefaultWorkspaceID); err != nil {
		t.Fatal(err)
	}
	if sections, err := GetSectionsByList(list.ID); err != nil || len(sections) != 0 {
		t.Fatalf("bulk deletion left a placeholder: %+v %v", sections, err)
	}
}
