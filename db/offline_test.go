package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
)

func initOfflineDatabase(t *testing.T) {
	t.Helper()
	t.Setenv("DB_PATH", filepath.Join(t.TempDir(), "offline.db"))
	Init()
	t.Cleanup(Close)
}

func offlineOperation(entity, action string, id int64, fields map[string]interface{}) OfflineOperation {
	values := make(map[string]json.RawMessage, len(fields))
	for key, value := range fields {
		values[key], _ = json.Marshal(value)
	}
	return OfflineOperation{ID: uuid.NewString(), Entity: entity, Action: action, EntityID: id, Values: values}
}

func offlineCreateTree() []OfflineOperation {
	return []OfflineOperation{
		offlineOperation("list", "create", -1, map[string]interface{}{"name": "Weekly"}),
		offlineOperation("section", "create", -1, map[string]interface{}{"name": "Dairy", "list_id": -1}),
		offlineOperation("item", "create", -1, map[string]interface{}{"name": "Milk", "section_id": -1}),
	}
}

func requireOfflineError(t *testing.T, err error, conflict bool, operationID string) {
	t.Helper()
	var inputErr *OfflineError
	if !errors.As(err, &inputErr) || inputErr.Conflict != conflict || inputErr.OperationID != operationID {
		t.Fatalf("error = %#v, want conflict %v, operation %s", err, conflict, operationID)
	}
}

func TestOfflineAtomicCRUDAndLostAcknowledgement(t *testing.T) {
	initOfflineDatabase(t)
	operations := offlineCreateTree()
	operations = append(operations,
		offlineOperation("list", "create", -2, map[string]interface{}{"name": "Second"}),
		offlineOperation("section", "create", -2, map[string]interface{}{"name": "Other", "list_id": -2}),
		offlineOperation("item", "update", -1, map[string]interface{}{"name": "Oat milk", "description": "Unsweetened", "quantity": 2, "completed": true, "uncertain": true, "sort_order": 3}),
		offlineOperation("item", "update", -1, map[string]interface{}{"section_id": -2}),
		offlineOperation("section", "update", -2, map[string]interface{}{"name": "Vegan", "sort_mode": "alphabetical_desc", "sort_order": 2}),
		offlineOperation("list", "update", -2, map[string]interface{}{"name": "Weekend", "icon": "🥛", "show_completed": false, "show_prices": true, "sort_order": 2}),
		offlineOperation("list", "delete", -1, nil),
	)
	request := OfflineSyncRequest{ClientID: uuid.NewString(), Operations: operations}
	response, err := ApplyOfflineSync(DefaultWorkspaceID, request, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !response.Changed || len(response.Results) != len(operations) {
		t.Fatalf("unexpected response: %#v", response)
	}
	snapshot := response.Snapshot
	if len(snapshot.Lists) != 1 || len(snapshot.Sections) != 1 || len(snapshot.Items) != 1 {
		t.Fatalf("cascade or move failed: %#v", snapshot)
	}
	if list := snapshot.Lists[0]; list.Name != "Weekend" || list.Icon != "🥛" || list.ShowCompleted || !list.ShowPrices || list.SortOrder != 2 || list.Stats.TotalItems != 1 || list.Stats.CompletedItems != 1 {
		t.Fatalf("list = %#v", list)
	}
	if section := snapshot.Sections[0]; section.Name != "Vegan" || section.SortMode != "alphabetical_desc" || section.SortOrder != 2 || section.ListID != snapshot.Lists[0].ID {
		t.Fatalf("section = %#v", section)
	}
	item := snapshot.Items[0]
	if item.Name != "Oat milk" || item.Description != "Unsweetened" || item.Quantity != 2 || !item.Completed || !item.Uncertain || item.SortOrder != 3 || item.SectionID != snapshot.Sections[0].ID {
		t.Fatalf("item = %#v", item)
	}

	// Simulate a lost acknowledgement and server restart before retrying every
	// create, update, move and delete with the original temporary references.
	Close()
	Init()
	replayed, err := ApplyOfflineSync(DefaultWorkspaceID, request, nil)
	if err != nil {
		t.Fatal(err)
	}
	if replayed.Changed || !reflect.DeepEqual(response.Results, replayed.Results) || !reflect.DeepEqual(response.Snapshot, replayed.Snapshot) {
		t.Fatalf("retry changed committed state: %#v", replayed)
	}
	var historyCount, receipts int
	if err := DB.QueryRow("SELECT usage_count FROM item_history WHERE name = 'Milk'").Scan(&historyCount); err != nil {
		t.Fatal(err)
	}
	if err := DB.QueryRow("SELECT COUNT(*) FROM offline_operations").Scan(&receipts); err != nil {
		t.Fatal(err)
	}
	if historyCount != 1 || receipts != len(operations) {
		t.Fatalf("retry duplicated side effects: history=%d, receipts=%d", historyCount, receipts)
	}
}

func TestOfflineConflictRollsBackMutationsReceiptsMappingsAndHooks(t *testing.T) {
	initOfflineDatabase(t)
	operations := offlineCreateTree()
	missingUpdate := offlineOperation("item", "update", 999999, map[string]interface{}{"completed": true})
	operations = append(operations, missingUpdate)
	hook := func(tx *sql.Tx, event OfflineItemEvent) error {
		_, err := tx.Exec("INSERT INTO webhook_outbox (event,payload) VALUES (?,?)", event.Event, []byte("test payload"))
		return err
	}
	_, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: uuid.NewString(), Operations: operations}, hook)
	requireOfflineError(t, err, true, missingUpdate.ID)
	for _, table := range []string{"lists", "sections", "items", "offline_operations", "offline_entity_ids", "item_history", "webhook_outbox"} {
		var count int
		if err := DB.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("%s contains %d rows after rejected batch", table, count)
		}
	}
}

func TestOfflineTemporaryIDsAreScopedPerClientAndEntity(t *testing.T) {
	initOfflineDatabase(t)
	firstClient, secondClient := uuid.NewString(), uuid.NewString()
	first, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: firstClient, Operations: offlineCreateTree()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	unknownParent := offlineOperation("section", "create", -2, map[string]interface{}{"name": "Wrong owner", "list_id": -1})
	_, err = ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: secondClient, Operations: []OfflineOperation{unknownParent}}, nil)
	requireOfflineError(t, err, true, unknownParent.ID)
	otherOperations := offlineCreateTree()
	otherOperations[0].Values["name"] = json.RawMessage(`"Other shopper"`)
	// Even the same operation UUID belongs to its own stable client ID.
	otherOperations[0].ID = first.Results[0].ID
	second, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: secondClient, Operations: otherOperations}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for index := 0; index < 3; index++ {
		if first.Results[index].ServerID == second.Results[index].ServerID {
			t.Fatalf("client IDs collided for entity %s", first.Results[index].Entity)
		}
	}
	if len(second.Snapshot.Items) != 2 || len(second.Snapshot.Sections) != 2 || len(second.Snapshot.Lists) != 2 {
		t.Fatalf("snapshot omitted another client's list: %#v", second.Snapshot)
	}
}

func TestOfflineRejectsReusedOperationAndTemporaryIDs(t *testing.T) {
	initOfflineDatabase(t)
	request := OfflineSyncRequest{ClientID: uuid.NewString(), Operations: offlineCreateTree()}
	if _, err := ApplyOfflineSync(DefaultWorkspaceID, request, nil); err != nil {
		t.Fatal(err)
	}
	changed := request.Operations[2]
	changed.Values = map[string]json.RawMessage{"name": json.RawMessage(`"Cheese"`), "section_id": json.RawMessage(`-1`)}
	_, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: request.ClientID, Operations: []OfflineOperation{changed}}, nil)
	requireOfflineError(t, err, true, changed.ID)
	changed.ID = uuid.NewString()
	_, err = ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: request.ClientID, Operations: []OfflineOperation{changed}}, nil)
	requireOfflineError(t, err, true, changed.ID)
	state, err := GetOfflineSnapshot(DefaultWorkspaceID)
	if err != nil || len(state.Items) != 1 || state.Items[0].Name != "Milk" {
		t.Fatalf("reused IDs changed state: %#v, %v", state, err)
	}
}

func TestOfflineSeparateBatchesExplicitCompletionAndIdempotentDelete(t *testing.T) {
	initOfflineDatabase(t)
	clientID := uuid.NewString()
	created, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: clientID, Operations: offlineCreateTree()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	itemID := created.Results[2].ServerID
	for _, completed := range []bool{true, false} {
		operation := offlineOperation("item", "update", -1, map[string]interface{}{"completed": completed})
		request := OfflineSyncRequest{ClientID: clientID, Operations: []OfflineOperation{operation}}
		for attempt := 0; attempt < 2; attempt++ {
			response, err := ApplyOfflineSync(DefaultWorkspaceID, request, nil)
			if err != nil || response.Snapshot.Items[0].Completed != completed {
				t.Fatalf("completion retry = %#v, %v", response, err)
			}
			if attempt == 1 && response.Changed {
				t.Fatal("acknowledged operation applied twice")
			}
		}
	}
	for _, entity := range []string{"item", "section", "list"} {
		operation := offlineOperation(entity, "delete", -1, nil)
		request := OfflineSyncRequest{ClientID: clientID, Operations: []OfflineOperation{operation}}
		if _, err := ApplyOfflineSync(DefaultWorkspaceID, request, nil); err != nil {
			t.Fatal(err)
		}
		// A fresh operation deleting the already missing row is safe too.
		request.Operations[0].ID = uuid.NewString()
		response, err := ApplyOfflineSync(DefaultWorkspaceID, request, nil)
		if err != nil || response.Changed {
			t.Fatalf("duplicate deletion = %#v, %v", response, err)
		}
	}
	missing := offlineOperation("item", "update", itemID, map[string]interface{}{"completed": true})
	_, err = ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: clientID, Operations: []OfflineOperation{missing}}, nil)
	requireOfflineError(t, err, true, missing.ID)
	snapshot, err := GetOfflineSnapshot(DefaultWorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(snapshot)
	if string(encoded) != `{"lists":[],"sections":[],"items":[]}` {
		t.Fatalf("empty snapshot = %s", encoded)
	}
}

func TestOfflineValidationRejectsInvalidFieldsAndReferences(t *testing.T) {
	initOfflineDatabase(t)
	clientID := uuid.NewString()
	created, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: clientID, Operations: offlineCreateTree()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, entity, field string
		value               interface{}
		conflict            bool
	}{
		{"empty item name", "item", "name", "", false},
		{"blank name", "item", "name", "   ", false},
		{"long item name", "item", "name", strings.Repeat("x", 201), false},
		{"long list name", "list", "name", strings.Repeat("x", 101), false},
		{"reserved section name", "section", "name", "[HISTORY]", false},
		{"long description", "item", "description", strings.Repeat("x", 501), false},
		{"long icon", "list", "icon", strings.Repeat("x", 21), false},
		{"invalid sort mode", "section", "sort_mode", "random", false},
		{"negative quantity", "item", "quantity", -1, false},
		{"fractional quantity", "item", "quantity", 1.5, false},
		{"unsafe quantity", "item", "quantity", int64(9007199254740992), false},
		{"negative order", "list", "sort_order", -1, false},
		{"string boolean", "item", "completed", "true", false},
		{"null boolean", "item", "completed", nil, false},
		{"null quantity", "item", "quantity", nil, false},
		{"negative price", "item", "price", -1, false},
		{"fractional price", "item", "price", 2.49, false},
		{"too high price", "item", "price", MaxItemPrice + 1, false},
		{"null description", "item", "description", nil, false},
		{"zero parent", "section", "list_id", 0, false},
		{"deleted destination list", "section", "list_id", 999999, true},
		{"deleted destination section", "item", "section_id", 999999, true},
		{"unknown temporary parent", "item", "section_id", -999, true},
		{"invalid active flag", "list", "is_active", "true", false},
		{"SQL field injection", "item", "name = ''; DELETE FROM items; --", "bad", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			index := map[string]int{"list": 0, "section": 1, "item": 2}[test.entity]
			operation := offlineOperation(test.entity, "update", created.Results[index].ServerID, map[string]interface{}{test.field: test.value})
			_, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: clientID, Operations: []OfflineOperation{operation}}, nil)
			requireOfflineError(t, err, test.conflict, operation.ID)
		})
	}
	after, err := GetOfflineSnapshot(DefaultWorkspaceID)
	if err != nil || !reflect.DeepEqual(created.Snapshot, after) {
		t.Fatalf("invalid changes mutated state: %#v, %v", after, err)
	}
}

func TestOfflineBatchEnvelopeAndCreateValidation(t *testing.T) {
	initOfflineDatabase(t)
	invalid := []OfflineOperation{
		offlineOperation("list", "create", 1, map[string]interface{}{"name": "Name"}),
		offlineOperation("list", "create", 0, map[string]interface{}{"name": "Name"}),
		offlineOperation("list", "create", -9007199254740992, map[string]interface{}{"name": "Name"}),
		offlineOperation("list", "create", -1, nil),
		offlineOperation("section", "create", -1, map[string]interface{}{"name": "Name"}),
		offlineOperation("item", "create", -1, map[string]interface{}{"name": "Name"}),
		offlineOperation("list", "delete", 1, map[string]interface{}{"name": "Name"}),
		offlineOperation("session", "delete", 1, nil),
		offlineOperation("item", "toggle", 1, nil),
	}
	for _, operation := range invalid {
		_, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: uuid.NewString(), Operations: []OfflineOperation{operation}}, nil)
		requireOfflineError(t, err, false, operation.ID)
	}
	_, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: "not-a-uuid"}, nil)
	requireOfflineError(t, err, false, "")
	_, err = ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: uuid.NewString(), Operations: make([]OfflineOperation, MaxOfflineOperations+1)}, nil)
	requireOfflineError(t, err, false, "")
}

func TestOfflineConcurrentRetryCreatesOnlyOnce(t *testing.T) {
	initOfflineDatabase(t)
	request := OfflineSyncRequest{ClientID: uuid.NewString(), Operations: offlineCreateTree()}
	var wait sync.WaitGroup
	for index := 0; index < 8; index++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			if _, err := ApplyOfflineSync(DefaultWorkspaceID, request, nil); err != nil {
				t.Errorf("concurrent retry: %v", err)
			}
		}()
	}
	wait.Wait()
	state, err := GetOfflineSnapshot(DefaultWorkspaceID)
	if err != nil || len(state.Lists) != 1 || len(state.Sections) != 1 || len(state.Items) != 1 {
		t.Fatalf("concurrent retry duplicated entities: %#v, %v", state, err)
	}
}

func TestOfflineWebhookHooksPreserveCascadeContextAndReplayOnce(t *testing.T) {
	initOfflineDatabase(t)
	var captured []OfflineItemEvent
	hook := func(_ *sql.Tx, event OfflineItemEvent) error { captured = append(captured, event); return nil }
	clientID := uuid.NewString()
	request := OfflineSyncRequest{ClientID: clientID, Operations: offlineCreateTree()}
	if _, err := ApplyOfflineSync(DefaultWorkspaceID, request, hook); err != nil {
		t.Fatal(err)
	}
	complete := offlineOperation("item", "update", -1, map[string]interface{}{"completed": true})
	if _, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: clientID, Operations: []OfflineOperation{complete}}, hook); err != nil {
		t.Fatal(err)
	}
	// Editing an already completed item emits updated, not completed again.
	edit := offlineOperation("item", "update", -1, map[string]interface{}{"completed": true, "description": "Organic"})
	deletion := offlineOperation("list", "delete", -1, nil)
	request.Operations = []OfflineOperation{edit, deletion}
	if _, err := ApplyOfflineSync(DefaultWorkspaceID, request, hook); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyOfflineSync(DefaultWorkspaceID, request, hook); err != nil {
		t.Fatal(err)
	}
	if len(captured) != 4 {
		t.Fatalf("events = %#v", captured)
	}
	for index, want := range []string{"item.created", "item.completed", "item.updated", "item.deleted"} {
		if event := captured[index]; event.Event != want || event.Item.Name != "Milk" || event.Section.Name != "Dairy" || event.List.Name != "Weekly" {
			t.Fatalf("event %d = %#v", index, event)
		}
	}
}

func TestOfflineSectionMoveKeepsChildrenAndListNamesRemainUnique(t *testing.T) {
	initOfflineDatabase(t)
	clientID := uuid.NewString()
	operations := append(offlineCreateTree(), offlineOperation("list", "create", -2, map[string]interface{}{"name": "Destination"}))
	created, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: clientID, Operations: operations}, nil)
	if err != nil {
		t.Fatal(err)
	}
	move := offlineOperation("section", "update", -1, map[string]interface{}{"list_id": -2})
	response, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: clientID, Operations: []OfflineOperation{move}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if response.Snapshot.Sections[0].ListID != created.Results[3].ServerID || response.Snapshot.Items[0].SectionID != created.Results[1].ServerID {
		t.Fatalf("moving a section lost its items: %#v", response.Snapshot)
	}
	duplicate := offlineOperation("list", "update", -2, map[string]interface{}{"name": "weekly"})
	_, err = ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: clientID, Operations: []OfflineOperation{duplicate}}, nil)
	requireOfflineError(t, err, true, duplicate.ID)
}

func TestOfflineUnchangedPatchPreservesVersionAndDoesNotEmitWebhook(t *testing.T) {
	initOfflineDatabase(t)
	clientID := uuid.NewString()
	created, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: clientID, Operations: offlineCreateTree()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DB.Exec("UPDATE items SET updated_at = 123 WHERE id = ?", created.Results[2].ServerID); err != nil {
		t.Fatal(err)
	}
	noOp := offlineOperation("item", "update", -1, map[string]interface{}{"completed": false, "name": "Milk", "quantity": 0})
	hook := func(_ *sql.Tx, _ OfflineItemEvent) error { t.Error("unchanged patch emitted webhook"); return nil }
	response, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: clientID, Operations: []OfflineOperation{noOp}}, hook)
	if err != nil {
		t.Fatal(err)
	}
	if response.Changed || response.Snapshot.Items[0].UpdatedAt != 123 {
		t.Fatalf("unchanged patch changed version: %#v", response)
	}
}

func TestOfflineDuplicateOperationInOneBatchCreatesOnlyOnce(t *testing.T) {
	initOfflineDatabase(t)
	operation := offlineOperation("list", "create", -1, map[string]interface{}{"name": "Shopping"})
	response, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: uuid.NewString(), Operations: []OfflineOperation{operation, operation}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Snapshot.Lists) != 1 || len(response.Results) != 2 || response.Results[0].ServerID != response.Results[1].ServerID {
		t.Fatalf("duplicate operation created twice: %#v", response)
	}
}

func TestOfflineListActivationIsExclusiveAndReplayPreservesLaterSelection(t *testing.T) {
	initOfflineDatabase(t)
	clientID := uuid.NewString()
	first := offlineOperation("list", "create", -1, map[string]interface{}{"name": "First", "is_active": true})
	second := offlineOperation("list", "create", -2, map[string]interface{}{"name": "Second", "is_active": true})
	created, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: clientID, Operations: []OfflineOperation{first, second}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertActive := func(snapshot OfflineSnapshot, expected int64) {
		t.Helper()
		var active []int64
		for _, list := range snapshot.Lists {
			if list.IsActive {
				active = append(active, list.ID)
			}
		}
		if len(active) != 1 || active[0] != expected {
			t.Fatalf("active lists = %v, want only %d", active, expected)
		}
	}
	assertActive(created.Snapshot, created.Results[1].ServerID)
	activation := offlineOperation("list", "update", -1, map[string]interface{}{"is_active": true})
	updated, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: clientID, Operations: []OfflineOperation{activation}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertActive(updated.Snapshot, created.Results[0].ServerID)
	// Retrying an older create must not make that list active again.
	retried, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: clientID, Operations: []OfflineOperation{second}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if retried.Changed {
		t.Fatal("retry changed active list")
	}
	assertActive(retried.Snapshot, created.Results[0].ServerID)
	missing := offlineOperation("item", "update", 999999, map[string]interface{}{"name": "Missing"})
	failedActivation := offlineOperation("list", "update", -2, map[string]interface{}{"is_active": true})
	_, err = ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: clientID, Operations: []OfflineOperation{failedActivation, missing}}, nil)
	requireOfflineError(t, err, true, missing.ID)
	after, err := GetOfflineSnapshot(DefaultWorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	assertActive(after, created.Results[0].ServerID)
}

func TestOfflineSnapshotExcludesReservedHistoryContainersAndCounters(t *testing.T) {
	initOfflineDatabase(t)
	clientID := uuid.NewString()
	created, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: clientID, Operations: offlineCreateTree()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a legacy imported database that predates reserved-name checks.
	historyList, err := CreateList(DefaultWorkspaceID, "[HISTORY]", "cart")
	if err != nil {
		t.Fatal(err)
	}
	listSection, err := CreateSectionForList(historyList.ID, "Legacy suggestions")
	if err != nil {
		t.Fatal(err)
	}
	historySection, err := CreateSectionForList(created.Results[0].ServerID, "[HISTORY]")
	if err != nil {
		t.Fatal(err)
	}
	for _, sectionID := range []int64{listSection.ID, historySection.ID} {
		item, err := CreateItem(sectionID, "Hidden history", "", 1, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := SetItemCompleted(item.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	assertSnapshot := func(snapshot OfflineSnapshot) {
		t.Helper()
		if !reflect.DeepEqual(snapshot, created.Snapshot) {
			t.Fatalf("history data leaked into shopping snapshot or counters: %#v", snapshot)
		}
	}
	snapshot, err := GetOfflineSnapshot(DefaultWorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	assertSnapshot(snapshot)
	replayed, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: clientID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertSnapshot(replayed.Snapshot)
	// Excluding a container from shopping does not delete any imported data.
	var itemCount int
	if err := DB.QueryRow("SELECT COUNT(*) FROM items").Scan(&itemCount); err != nil {
		t.Fatal(err)
	}
	if itemCount != 3 {
		t.Fatalf("history filtering deleted records: count=%d", itemCount)
	}
}

func TestOfflineDefaultSortOrderCannotExceedJavaScriptSafeInteger(t *testing.T) {
	initOfflineDatabase(t)
	clientID := uuid.NewString()
	maximum := offlineOperation("list", "create", -1, map[string]interface{}{"name": "Maximum", "sort_order": maxOfflineInteger})
	if _, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: clientID, Operations: []OfflineOperation{maximum}}, nil); err != nil {
		t.Fatal(err)
	}
	appendList := offlineOperation("list", "create", -2, map[string]interface{}{"name": "After maximum"})
	_, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: clientID, Operations: []OfflineOperation{appendList}}, nil)
	requireOfflineError(t, err, true, appendList.ID)
	snapshot, err := GetOfflineSnapshot(DefaultWorkspaceID)
	if err != nil || len(snapshot.Lists) != 1 {
		t.Fatalf("unsafe default order was saved: %#v, %v", snapshot, err)
	}
}

func TestOfflineMoveToAnotherListStaysInsideTheWorkspace(t *testing.T) {
	initOfflineDatabase(t)
	first, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: uuid.NewString(), Operations: []OfflineOperation{
		offlineOperation("list", "create", -1, map[string]interface{}{"name": "Rewe"}),
		offlineOperation("section", "create", -1, map[string]interface{}{"name": "Dairy", "list_id": -1}),
		offlineOperation("list", "create", -2, map[string]interface{}{"name": "Lidl"}),
		offlineOperation("section", "create", -2, map[string]interface{}{"name": "Fridge", "list_id": -2}),
		offlineOperation("item", "create", -1, map[string]interface{}{"name": "Milk", "section_id": -1}),
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var lidlSection, milk int64
	for _, section := range first.Snapshot.Sections {
		if section.Name == "Fridge" {
			lidlSection = section.ID
		}
	}
	milk = first.Snapshot.Items[0].ID

	moved, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: uuid.NewString(), Operations: []OfflineOperation{
		offlineOperation("item", "update", milk, map[string]interface{}{"section_id": lidlSection, "sort_order": 0}),
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := moved.Snapshot.Items[0]; got.ID != milk || got.SectionID != lidlSection {
		t.Fatalf("item was not moved to the other list: %#v", got)
	}
	for _, list := range moved.Snapshot.Lists {
		want := 0
		if list.Name == "Lidl" {
			want = 1
		}
		if list.Stats.TotalItems != want {
			t.Fatalf("list %q has %d items, want %d", list.Name, list.Stats.TotalItems, want)
		}
	}

	// A section of another workspace is not a valid destination.
	user, err := CreateUser("mover", "Mover", "correct horse battery", false)
	if err != nil {
		t.Fatal(err)
	}
	other, err := CreateWorkspace("other", "", user.ID)
	if err != nil {
		t.Fatal(err)
	}
	foreignList, err := CreateList(other.ID, "Foreign", "")
	if err != nil {
		t.Fatal(err)
	}
	foreignSection, err := CreateSectionForList(foreignList.ID, "Foreign section")
	if err != nil {
		t.Fatal(err)
	}
	escape := offlineOperation("item", "update", milk, map[string]interface{}{"section_id": foreignSection.ID})
	_, err = ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: uuid.NewString(), Operations: []OfflineOperation{escape}}, nil)
	requireOfflineError(t, err, true, escape.ID)
	var sectionID int64
	if err := DB.QueryRow("SELECT section_id FROM items WHERE id = ?", milk).Scan(&sectionID); err != nil || sectionID != lidlSection {
		t.Fatalf("item left its workspace: section %d, err %v", sectionID, err)
	}
}

func TestOfflinePrependRetry(t *testing.T) {
	initOfflineDatabase(t)
	op := offlineOperation("item", "create", -2, map[string]interface{}{"name": "Bread", "section_id": -1})
	op.Prepend = true
	req := OfflineSyncRequest{ClientID: uuid.NewString(), Operations: append(offlineCreateTree(), op)}
	for range 2 {
		response, err := ApplyOfflineSync(DefaultWorkspaceID, req, nil)
		if err != nil {
			t.Fatal(err)
		}
		for index, order := range []int{1, 0} {
			item, err := GetItemByID(response.Results[2+index].ServerID)
			if err != nil || item.SortOrder != order {
				t.Fatalf("item = %+v, error = %v, want order %d", item, err, order)
			}
		}
	}
}

func TestOfflineAppendIgnoresStalePositionAfterAnotherDevicePrepends(t *testing.T) {
	initOfflineDatabase(t)
	setup, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: uuid.NewString(), Operations: append(offlineCreateTree(),
		offlineOperation("item", "create", -2, map[string]interface{}{"name": "Eggs", "section_id": -1}))}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sectionID := setup.Results[1].ServerID

	// Device B puts two items at the top: Milk and Eggs move from 0,1 to 2,3.
	for i, name := range []string{"Tea", "Jam"} {
		op := offlineOperation("item", "create", int64(-1-i), map[string]interface{}{"name": name, "section_id": sectionID})
		op.Prepend = true
		if _, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: uuid.NewString(), Operations: []OfflineOperation{op}}, nil); err != nil {
			t.Fatal(err)
		}
	}

	// Device A was offline and computed position 2 for Bread (after Milk 0, Eggs 1).
	response, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: uuid.NewString(), Operations: []OfflineOperation{
		offlineOperation("item", "create", -1, map[string]interface{}{"name": "Bread", "section_id": sectionID, "sort_order": 2}),
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	items, err := GetItemsBySection(sectionID)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, item := range items {
		names = append(names, item.Name)
	}
	if got := strings.Join(names, ","); got != "Jam,Tea,Milk,Eggs,Bread" {
		t.Fatalf("order = %s, want Bread last", got)
	}
	bread, err := GetItemByID(response.Results[0].ServerID)
	if err != nil || bread.SortOrder != 4 {
		t.Fatalf("bread = %+v, err %v; want sort_order 4", bread, err)
	}
}

func offlinePlaceItem(id int64, place string, fields map[string]interface{}) OfflineOperation {
	op := offlineOperation("item", "update", id, fields)
	op.Place = json.RawMessage(place)
	return op
}

func syncPlacement(t *testing.T, clientID string, ops ...OfflineOperation) *OfflineSyncResponse {
	t.Helper()
	response, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: clientID, Operations: ops}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func requirePlacementOrder(t *testing.T, response *OfflineSyncResponse, sectionID int64, want string) {
	t.Helper()
	var rows []string
	for _, item := range response.Snapshot.Items {
		if item.SectionID == sectionID {
			rows = append(rows, fmt.Sprintf("%s=%d", item.Name, item.SortOrder))
		}
	}
	if got := strings.Join(rows, ", "); got != want {
		t.Fatalf("section %d: got %q, want %q", sectionID, got, want)
	}
}

func TestOfflinePlaceBeforePreservesConcurrentPrependAndRetry(t *testing.T) {
	initOfflineDatabase(t)
	client := uuid.NewString()
	setup := syncPlacement(t, client, append(offlineCreateTree(),
		offlineOperation("item", "create", -2, map[string]interface{}{"name": "Eggs", "section_id": -1}))...)
	sectionID := setup.Results[1].ServerID
	move := offlinePlaceItem(-2, `{"before":-1}`, nil)

	tea := offlineOperation("item", "create", -1, map[string]interface{}{"name": "Tea", "section_id": sectionID})
	tea.Prepend = true
	syncPlacement(t, uuid.NewString(), tea)
	first := syncPlacement(t, client, move)
	requirePlacementOrder(t, first, sectionID, "Tea=0, Eggs=1, Milk=2")
	retry := syncPlacement(t, client, move)
	if retry.Changed || !reflect.DeepEqual(retry.Results, first.Results) || !reflect.DeepEqual(retry.Snapshot, first.Snapshot) {
		t.Fatalf("retry changed placement: %#v", retry)
	}
	move.Place = json.RawMessage(`{"after":-1}`)
	_, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: client, Operations: []OfflineOperation{move}}, nil)
	requireOfflineError(t, err, true, move.ID)
}

func TestOfflinePlaceInDestinationSection(t *testing.T) {
	initOfflineDatabase(t)
	client := uuid.NewString()
	setup := syncPlacement(t, client, append(offlineCreateTree(),
		offlineOperation("section", "create", -2, map[string]interface{}{"name": "Pantry", "list_id": -1}),
		offlineOperation("item", "create", -2, map[string]interface{}{"name": "Tea", "section_id": -2}),
		offlineOperation("item", "create", -3, map[string]interface{}{"name": "Rice", "section_id": -2}))...)
	dairy, pantry := setup.Results[1].ServerID, setup.Results[3].ServerID
	move := offlinePlaceItem(-1, `{"after":-2}`, map[string]interface{}{"section_id": -2})
	moved := syncPlacement(t, client, move)
	requirePlacementOrder(t, moved, dairy, "")
	requirePlacementOrder(t, moved, pantry, "Tea=0, Milk=1, Rice=2")

	last := syncPlacement(t, client, offlinePlaceItem(-2, `{"last":true}`, nil))
	requirePlacementOrder(t, last, pantry, "Milk=1, Rice=2, Tea=3")
	deleted := syncPlacement(t, client, offlineOperation("item", "delete", -2, nil), offlinePlaceItem(-1, `{"before":-2}`, nil))
	requirePlacementOrder(t, deleted, pantry, "Rice=2, Milk=3")

	// Rice remains in the pantry, so it cannot anchor a move back to empty Dairy.
	moved = syncPlacement(t, client, offlinePlaceItem(-1, `{"before":-3}`, map[string]interface{}{"section_id": -1}))
	requirePlacementOrder(t, moved, dairy, "Milk=0")
	requirePlacementOrder(t, moved, pantry, "Rice=2")
}

func TestOfflineForeignPlacementAnchorFallsBackToLast(t *testing.T) {
	initOfflineDatabase(t)
	other := newHousehold(t, "other")
	before, err := GetOfflineSnapshot(other.workspace.ID)
	if err != nil {
		t.Fatal(err)
	}
	client := uuid.NewString()
	setup := syncPlacement(t, client, append(offlineCreateTree(),
		offlineOperation("item", "create", -2, map[string]interface{}{"name": "Eggs", "section_id": -1}))...)
	moved := syncPlacement(t, client, offlinePlaceItem(-1, fmt.Sprintf(`{"before":%d}`, other.item.ID), nil))
	requirePlacementOrder(t, moved, setup.Results[1].ServerID, "Eggs=1, Milk=2")
	after, err := GetOfflineSnapshot(other.workspace.ID)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("foreign snapshot changed: %#v, error %v", after, err)
	}
}

func TestOfflinePlacementValidation(t *testing.T) {
	initOfflineDatabase(t)
	client := uuid.NewString()
	setup := syncPlacement(t, client, offlineCreateTree()...)
	for _, place := range []string{`null`, `[]`, `{}`, `true`, `{"last":false}`, `{"last":1}`, `{"before":null}`, `{"before":0}`,
		`{"after":"1"}`, `{"after":1.5}`, `{"before":9007199254740992}`, `{"first":true}`, `{"last":true,"before":2}`,
		`{"after":2,"after":3}`, `{"before":-1}`, fmt.Sprintf(`{"after":%d}`, setup.Results[2].ServerID)} {
		t.Run(place, func(t *testing.T) {
			op := offlinePlaceItem(-1, place, nil)
			_, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: client, Operations: []OfflineOperation{op}}, nil)
			requireOfflineError(t, err, false, op.ID)
		})
	}
	for _, op := range []OfflineOperation{
		offlineOperation("list", "update", -1, nil),
		offlineOperation("section", "update", -1, nil),
		offlineOperation("item", "create", -2, map[string]interface{}{"name": "Eggs", "section_id": -1}),
		offlineOperation("item", "delete", -1, nil),
		offlineOperation("item", "update", -1, map[string]interface{}{"sort_order": 0}),
	} {
		op.Place = json.RawMessage(`{"last":true}`)
		_, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: client, Operations: []OfflineOperation{op}}, nil)
		requireOfflineError(t, err, false, op.ID)
	}
}

func TestOfflinePlacementMaximumSortOrder(t *testing.T) {
	initOfflineDatabase(t)
	client := uuid.NewString()
	setup := syncPlacement(t, client, append(offlineCreateTree(),
		offlineOperation("item", "create", -2, map[string]interface{}{"name": "Eggs", "section_id": -1}),
		offlineOperation("item", "update", -2, map[string]interface{}{"sort_order": maxOfflineInteger}))...)
	for _, place := range []string{`{"last":true}`, `{"before":-2}`, `{"after":-2}`} {
		op := offlinePlaceItem(-1, place, nil)
		_, err := ApplyOfflineSync(DefaultWorkspaceID, OfflineSyncRequest{ClientID: client, Operations: []OfflineOperation{op}}, nil)
		requireOfflineError(t, err, true, op.ID)
	}
	moved := syncPlacement(t, client, offlinePlaceItem(-2, `{"before":-1}`, nil))
	requirePlacementOrder(t, moved, setup.Results[1].ServerID, "Eggs=0, Milk=1")
}

func TestOfflinePlacementReportsSiblingShiftWithUnchangedItemOrder(t *testing.T) {
	initOfflineDatabase(t)
	client := uuid.NewString()
	setup := syncPlacement(t, client, append(offlineCreateTree(),
		offlineOperation("item", "create", -2, map[string]interface{}{"name": "Eggs", "section_id": -1}),
		offlineOperation("item", "create", -3, map[string]interface{}{"name": "Tea", "section_id": -1}))...)
	move := OfflineSyncRequest{ClientID: client, Operations: []OfflineOperation{offlinePlaceItem(-2, `{"after":-1}`, nil)}}
	var events []OfflineItemEvent
	hook := func(_ *sql.Tx, event OfflineItemEvent) error {
		events = append(events, event)
		return nil
	}
	for _, wantChanged := range []bool{true, false} {
		response, err := ApplyOfflineSync(DefaultWorkspaceID, move, hook)
		if err != nil {
			t.Fatal(err)
		}
		if response.Changed != wantChanged || len(events) != 1 || events[0].Event != "item.updated" || events[0].Item.ID != setup.Results[3].ServerID {
			t.Fatalf("changed = %v, events = %+v", response.Changed, events)
		}
		requirePlacementOrder(t, response, setup.Results[1].ServerID, "Milk=0, Eggs=1, Tea=3")
	}
}

func TestOfflineUnknownTemporaryAnchorFallsBackToLast(t *testing.T) {
	initOfflineDatabase(t)
	client := uuid.NewString()
	setup := syncPlacement(t, client, append(offlineCreateTree(),
		offlineOperation("item", "create", -2, map[string]interface{}{"name": "Eggs", "section_id": -1}))...)
	sectionID := setup.Results[1].ServerID
	// The anchor's create was discarded on the device, so the server never saw -999.
	response := syncPlacement(t, client, offlinePlaceItem(-1, `{"after":-999}`, nil))
	requirePlacementOrder(t, response, sectionID, "Eggs=1, Milk=2")
}

func TestOfflinePlacementRepairsOnlyTiedSiblingsWithAnAnchor(t *testing.T) {
	for _, tc := range []struct {
		name      string
		a, b      int64
		placement string
		want      string
	}{
		{"after first tied item", 0, 0, `{"after":-1}`, "A=0, C=1, B=2"},
		{"before second tied item", 0, 0, `{"before":-2}`, "A=0, C=1, B=2"},
		{"ties at maximum", maxOfflineInteger, maxOfflineInteger, `{"after":-1}`, "A=0, C=1, B=2"},
		{"distinct orders preserve gaps", 5, 9, `{"after":-1}`, "A=5, C=6, B=10"},
		{"missing anchor preserves ties", 4, 4, `{"before":99999}`, "A=4, B=4, C=5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			initOfflineDatabase(t)
			client := uuid.NewString()
			ops := offlineCreateTree()[:2]
			for i, name := range []string{"A", "B", "C"} {
				ops = append(ops, offlineOperation("item", "create", -int64(i+1), map[string]interface{}{"name": name, "section_id": -1}))
			}
			setup := syncPlacement(t, client, ops...)
			sectionID := setup.Results[1].ServerID
			if _, err := DB.Exec(`UPDATE items SET updated_at = 42,
				sort_order = CASE name WHEN 'A' THEN ? WHEN 'B' THEN ? ELSE 1 END WHERE section_id = ?`, tc.a, tc.b, sectionID); err != nil {
				t.Fatal(err)
			}
			if tc.a != tc.b {
				// Even a write restoring the same value would touch this unaffected sibling.
				if _, err := DB.Exec(`CREATE TRIGGER protect_anchor BEFORE UPDATE ON items WHEN OLD.name = 'A'
					BEGIN SELECT RAISE(ABORT, 'unexpected anchor update'); END`); err != nil {
					t.Fatal(err)
				}
			}
			result := syncPlacement(t, client, offlinePlaceItem(-3, tc.placement, nil))
			requirePlacementOrder(t, result, sectionID, tc.want)
			for _, item := range result.Snapshot.Items {
				if item.Name != "C" && item.UpdatedAt != 42 {
					t.Fatalf("sibling %s updated_at = %d, want 42", item.Name, item.UpdatedAt)
				}
			}
		})
	}
}

func TestOfflineRetryPrependAndPlacementAfterTemporaryAnchor(t *testing.T) {
	initOfflineDatabase(t)
	setup := syncPlacement(t, uuid.NewString(), append(offlineCreateTree(),
		offlineOperation("item", "create", -2, map[string]interface{}{"section_id": -1, "name": "Eggs"}))...)
	sectionID, eggsID := setup.Results[1].ServerID, setup.Results[3].ServerID
	client := uuid.NewString()
	tea := offlineOperation("item", "create", -1, map[string]interface{}{"section_id": sectionID, "name": "Tea"})
	tea.Prepend = true
	batch := []OfflineOperation{tea, offlinePlaceItem(eggsID, `{"after":-1}`, nil)}
	first := syncPlacement(t, client, batch...)
	requirePlacementOrder(t, first, sectionID, "Tea=0, Eggs=1, Milk=2")

	retry := syncPlacement(t, client, batch...)
	if retry.Changed || !reflect.DeepEqual(retry.Results, first.Results) || !reflect.DeepEqual(retry.Snapshot, first.Snapshot) {
		t.Fatalf("retry changed receipts or rows: %+v", retry)
	}
	var mapped int64
	if err := DB.QueryRow(`SELECT server_id FROM offline_entity_ids WHERE client_id = ? AND entity = 'item' AND temporary_id = ?`,
		client, tea.EntityID).Scan(&mapped); err != nil {
		t.Fatal(err)
	}
	if mapped <= 0 || mapped != retry.Results[0].ServerID || mapped != retry.Snapshot.Items[0].ID {
		t.Fatalf("temporary Tea ID maps to %d, receipt %d, item %d", mapped, retry.Results[0].ServerID, retry.Snapshot.Items[0].ID)
	}
}
