package db

import (
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Section represents a shopping list section
type Section struct {
	ID          int64     `json:"id"`
	ListID      int64     `json:"list_id"`
	Name        string    `json:"name"`
	IsTemporary bool      `json:"is_temporary,omitempty"`
	SortOrder   int       `json:"sort_order"`
	SortMode    string    `json:"sort_mode"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   int64     `json:"updated_at"`
	Items       []Item    `json:"items"`
}

// Item represents a shopping list item
type Item struct {
	ID          int64     `json:"id"`
	SectionID   int64     `json:"section_id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Completed   bool      `json:"completed"`
	Uncertain   bool      `json:"uncertain"`
	Quantity    int       `json:"quantity"`
	SortOrder   int       `json:"sort_order"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   int64     `json:"updated_at"`
}

// Session represents a user session
type Session struct {
	ID          string
	ExpiresAt   int64
	UserID      int64 // 0 for the legacy shared-password session
	WorkspaceID int64 // 0 until a workspace has been chosen
}

// List represents a shopping list
type List struct {
	ID            int64     `json:"id"`
	Name          string    `json:"name"`
	Icon          string    `json:"icon"`
	SortOrder     int       `json:"sort_order"`
	IsActive      bool      `json:"is_active"`
	ShowCompleted bool      `json:"show_completed"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     int64     `json:"updated_at"`
	Stats         Stats     `json:"stats,omitempty"`
}

// Template represents a reusable template
type Template struct {
	ID          int64          `json:"id"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	SortOrder   int            `json:"sort_order"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   int64          `json:"updated_at"`
	Items       []TemplateItem `json:"items,omitempty"`
}

// TemplateItem represents an item in a template
type TemplateItem struct {
	ID          int64     `json:"id"`
	TemplateID  int64     `json:"template_id"`
	SectionName string    `json:"section_name"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	SortOrder   int       `json:"sort_order"`
	CreatedAt   time.Time `json:"created_at"`
}

// ==================== LISTS ====================

// listSelectWithStats is a shared SELECT that joins lists with aggregated item stats in a single query.
const listSelectWithStats = `
	SELECT l.id, l.name, COALESCE(l.icon, '🛒'), l.sort_order, l.is_active,
	       COALESCE(l.show_completed, TRUE), l.created_at, COALESCE(l.updated_at, 0),
	       COALESCE(COUNT(i.id), 0) AS total_items,
	       COALESCE(SUM(CASE WHEN i.completed = TRUE THEN 1 ELSE 0 END), 0) AS completed_items
	FROM lists l
	LEFT JOIN sections s ON s.list_id = l.id
	LEFT JOIN items i ON i.section_id = s.id
`

// scanListWithStats scans one row produced by listSelectWithStats and populates stats.
func scanListWithStats(scanner interface {
	Scan(dest ...interface{}) error
}) (List, error) {
	var l List
	var total, completed int
	if err := scanner.Scan(&l.ID, &l.Name, &l.Icon, &l.SortOrder, &l.IsActive, &l.ShowCompleted, &l.CreatedAt, &l.UpdatedAt, &total, &completed); err != nil {
		return l, err
	}
	l.Stats.TotalItems = total
	l.Stats.CompletedItems = completed
	if total > 0 {
		l.Stats.Percentage = (completed * 100) / total
	}
	return l, nil
}

// GetAllLists returns the shopping lists of one workspace with their stats (single query with GROUP BY).
func GetAllLists(workspaceID int64) ([]List, error) {
	rows, err := DB.Query(listSelectWithStats+`
		WHERE l.workspace_id = ?
		GROUP BY l.id
		ORDER BY l.sort_order ASC
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var lists []List
	for rows.Next() {
		l, err := scanListWithStats(rows)
		if err != nil {
			return nil, err
		}
		lists = append(lists, l)
	}
	return lists, nil
}

// GetListByID returns a single list by ID with stats.
func GetListByID(id int64) (*List, error) {
	row := DB.QueryRow(listSelectWithStats+`
		WHERE l.id = ?
		GROUP BY l.id
	`, id)
	l, err := scanListWithStats(row)
	if err != nil {
		return nil, err
	}
	return &l, nil
}

// GetActiveList returns the currently active list with stats.
func GetActiveList(workspaceID int64) (*List, error) {
	row := DB.QueryRow(listSelectWithStats+`
		WHERE l.is_active = TRUE AND l.workspace_id = ?
		GROUP BY l.id
		LIMIT 1
	`, workspaceID)
	l, err := scanListWithStats(row)
	if err != nil {
		return nil, err
	}
	return &l, nil
}

// CreateList creates a new shopping list
func CreateList(workspaceID int64, name, icon string) (*List, error) {
	var maxOrder int
	DB.QueryRow("SELECT COALESCE(MAX(sort_order), -1) FROM lists WHERE workspace_id = ?", workspaceID).Scan(&maxOrder)

	if icon == "" {
		icon = "🛒"
	}

	result, err := DB.Exec(`
		INSERT INTO lists (name, icon, sort_order, is_active, workspace_id) VALUES (?, ?, ?, FALSE, ?)
	`, name, icon, maxOrder+1, workspaceID)
	if err != nil {
		return nil, err
	}

	id, _ := result.LastInsertId()
	return GetListByID(id)
}

// ListNameExists checks if a list with the given name already exists (case-insensitive)
// excludeID allows excluding a specific list (useful when updating)
func ListNameExists(workspaceID int64, name string, excludeID int64) (bool, error) {
	var count int
	var err error
	if excludeID > 0 {
		err = DB.QueryRow(`
			SELECT COUNT(*) FROM lists
			WHERE workspace_id = ? AND name = ? COLLATE NOCASE AND id != ?
		`, workspaceID, name, excludeID).Scan(&count)
	} else {
		err = DB.QueryRow(`
			SELECT COUNT(*) FROM lists
			WHERE workspace_id = ? AND name = ? COLLATE NOCASE
		`, workspaceID, name).Scan(&count)
	}
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// UpdateList updates a list's name and icon
func UpdateList(id int64, name, icon string) (*List, error) {
	if icon == "" {
		_, err := DB.Exec(`UPDATE lists SET name = ?, updated_at = strftime('%s', 'now') WHERE id = ?`, name, id)
		if err != nil {
			return nil, err
		}
	} else {
		_, err := DB.Exec(`UPDATE lists SET name = ?, icon = ?, updated_at = strftime('%s', 'now') WHERE id = ?`, name, icon, id)
		if err != nil {
			return nil, err
		}
	}
	return GetListByID(id)
}

// ToggleListShowCompleted toggles the show_completed flag on a list
func ToggleListShowCompleted(id int64) (*List, error) {
	_, err := DB.Exec(`UPDATE lists SET show_completed = NOT COALESCE(show_completed, TRUE), updated_at = strftime('%s', 'now') WHERE id = ?`, id)
	if err != nil {
		return nil, err
	}
	return GetListByID(id)
}

// SetListShowCompleted explicitly sets the show_completed flag on a list
func SetListShowCompleted(id int64, value bool) (*List, error) {
	_, err := DB.Exec(`UPDATE lists SET show_completed = ?, updated_at = strftime('%s', 'now') WHERE id = ?`, value, id)
	if err != nil {
		return nil, err
	}
	return GetListByID(id)
}

// GetShowCompletedForSection returns the show_completed setting for the list a section belongs to
func GetShowCompletedForSection(sectionID int64) bool {
	var showCompleted bool
	err := DB.QueryRow(`SELECT COALESCE(l.show_completed, TRUE) FROM lists l JOIN sections s ON s.list_id = l.id WHERE s.id = ?`, sectionID).Scan(&showCompleted)
	if err != nil {
		return true
	}
	return showCompleted
}

// DeleteList deletes a list and all its sections/items
func DeleteList(id int64) error {
	_, err := DB.Exec(`DELETE FROM lists WHERE id = ?`, id)
	return err
}

// SetActiveList sets a list as the active one
func SetActiveList(id int64) error {
	tx, err := DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Deactivate the other lists of the same workspace only
	_, err = tx.Exec("UPDATE lists SET is_active = FALSE WHERE workspace_id = (SELECT workspace_id FROM lists WHERE id = ?)", id)
	if err != nil {
		return err
	}

	// Activate the selected list
	_, err = tx.Exec("UPDATE lists SET is_active = TRUE, updated_at = strftime('%s', 'now') WHERE id = ?", id)
	if err != nil {
		return err
	}

	return tx.Commit()
}

// MoveListUp moves a list up in sort order
func MoveListUp(id int64) error {
	tx, err := DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// sort_order is numbered per workspace, so a move only touches the
	// neighbours inside the moved list's own workspace.
	var currentOrder int
	var workspaceID int64
	err = tx.QueryRow("SELECT sort_order, workspace_id FROM lists WHERE id = ?", id).Scan(&currentOrder, &workspaceID)
	if err != nil {
		return err
	}

	if currentOrder == 0 {
		return nil
	}

	_, err = tx.Exec(`UPDATE lists SET sort_order = sort_order + 1 WHERE sort_order = ? AND workspace_id = ?`, currentOrder-1, workspaceID)
	if err != nil {
		return err
	}

	_, err = tx.Exec(`UPDATE lists SET sort_order = ? WHERE id = ?`, currentOrder-1, id)
	if err != nil {
		return err
	}

	return tx.Commit()
}

// MoveListDown moves a list down in sort order
func MoveListDown(id int64) error {
	tx, err := DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var currentOrder, maxOrder int
	var workspaceID int64
	err = tx.QueryRow("SELECT sort_order, workspace_id FROM lists WHERE id = ?", id).Scan(&currentOrder, &workspaceID)
	if err != nil {
		return err
	}
	err = tx.QueryRow("SELECT MAX(sort_order) FROM lists WHERE workspace_id = ?", workspaceID).Scan(&maxOrder)
	if err != nil {
		return err
	}

	if currentOrder >= maxOrder {
		return nil
	}

	_, err = tx.Exec(`UPDATE lists SET sort_order = sort_order - 1 WHERE sort_order = ? AND workspace_id = ?`, currentOrder+1, workspaceID)
	if err != nil {
		return err
	}

	_, err = tx.Exec(`UPDATE lists SET sort_order = ? WHERE id = ?`, currentOrder+1, id)
	if err != nil {
		return err
	}

	return tx.Commit()
}

// GetListStats returns stats for a specific list using a single aggregated query.
func GetListStats(listID int64) Stats {
	var stats Stats
	DB.QueryRow(`
		SELECT COUNT(i.id), COALESCE(SUM(CASE WHEN i.completed = TRUE THEN 1 ELSE 0 END), 0)
		FROM items i
		JOIN sections s ON i.section_id = s.id
		WHERE s.list_id = ?
	`, listID).Scan(&stats.TotalItems, &stats.CompletedItems)
	if stats.TotalItems > 0 {
		stats.Percentage = (stats.CompletedItems * 100) / stats.TotalItems
	}
	return stats
}

// ==================== SECTIONS ====================

func GetAllSections(workspaceID int64) ([]Section, error) {
	activeList, err := GetActiveList(workspaceID)
	if err != nil {
		// Fallback: no active list, return every section of the workspace
		return getAllSectionsInWorkspace(workspaceID)
	}
	return GetSectionsByList(activeList.ID)
}

// scanSectionRows reads all section rows into memory, then closes the result set.
// Must be called before any nested queries (required because MaxOpenConns=1).
func scanSectionRows(rows *sql.Rows) ([]Section, error) {
	defer rows.Close()
	var sections []Section
	for rows.Next() {
		var s Section
		if err := rows.Scan(&s.ID, &s.ListID, &s.Name, &s.SortOrder, &s.SortMode, &s.CreatedAt, &s.UpdatedAt, &s.IsTemporary); err != nil {
			return nil, err
		}
		sections = append(sections, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return sections, nil
}

// GetSectionsByList returns all sections for a specific list along with their items.
func GetSectionsByList(listID int64) ([]Section, error) {
	rows, err := DB.Query(`
		SELECT id, list_id, name, sort_order, COALESCE(sort_mode, 'manual'), created_at, COALESCE(updated_at, 0), is_temporary
		FROM sections
		WHERE list_id = ?
		ORDER BY sort_order ASC
	`, listID)
	if err != nil {
		return nil, err
	}

	sections, err := scanSectionRows(rows)
	if err != nil {
		return nil, err
	}

	// Nested queries run AFTER the outer Rows are closed (MaxOpenConns=1 requires this).
	for i := range sections {
		sections[i].Items, err = getItemsBySectionWithMode(sections[i].ID, sections[i].SortMode)
		if err != nil {
			return nil, err
		}
	}
	return sections, nil
}

// getAllSectionsInWorkspace returns all sections of a workspace (fallback when it has no active list).
func getAllSectionsInWorkspace(workspaceID int64) ([]Section, error) {
	rows, err := DB.Query(`
		SELECT s.id, s.list_id, s.name, s.sort_order, COALESCE(s.sort_mode, 'manual'), s.created_at, COALESCE(s.updated_at, 0), s.is_temporary
		FROM sections s JOIN lists l ON l.id = s.list_id
		WHERE l.workspace_id = ?
		ORDER BY s.sort_order ASC
	`, workspaceID)
	if err != nil {
		return nil, err
	}

	sections, err := scanSectionRows(rows)
	if err != nil {
		return nil, err
	}

	for i := range sections {
		sections[i].Items, err = getItemsBySectionWithMode(sections[i].ID, sections[i].SortMode)
		if err != nil {
			return nil, err
		}
	}
	return sections, nil
}

func GetSectionByID(id int64) (*Section, error) {
	var s Section
	err := DB.QueryRow(`
		SELECT id, list_id, name, sort_order, COALESCE(sort_mode, 'manual'), created_at, COALESCE(updated_at, 0), is_temporary
		FROM sections WHERE id = ?
	`, id).Scan(&s.ID, &s.ListID, &s.Name, &s.SortOrder, &s.SortMode, &s.CreatedAt, &s.UpdatedAt, &s.IsTemporary)
	if err != nil {
		return nil, err
	}
	s.Items, err = getItemsBySectionWithMode(s.ID, s.SortMode)
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func CreateSection(workspaceID int64, name string) (*Section, error) {
	activeList, err := GetActiveList(workspaceID)
	if err != nil {
		return nil, fmt.Errorf("no active list found")
	}
	return CreateSectionForList(activeList.ID, name)
}

// CreateSectionForList creates a section for a specific list
func CreateSectionForList(listID int64, name string) (*Section, error) {
	// Get max sort_order for this list
	var maxOrder int
	DB.QueryRow("SELECT COALESCE(MAX(sort_order), -1) FROM sections WHERE list_id = ?", listID).Scan(&maxOrder)

	result, err := DB.Exec(`
		INSERT INTO sections (name, sort_order, list_id) VALUES (?, ?, ?)
	`, name, maxOrder+1, listID)
	if err != nil {
		return nil, err
	}

	id, _ := result.LastInsertId()
	return GetSectionByID(id)
}

func UpdateSection(id int64, name string) (*Section, error) {
	_, err := DB.Exec(`UPDATE sections SET name = ?, updated_at = strftime('%s', 'now') WHERE id = ? AND NOT is_temporary`, name, id)
	if err != nil {
		return nil, err
	}
	return GetSectionByID(id)
}

// UpdateSectionSortMode updates the sort mode for a section
func UpdateSectionSortMode(id int64, sortMode string) (*Section, error) {
	// Validate sort mode
	if sortMode != "manual" && sortMode != "alphabetical" && sortMode != "alphabetical_desc" {
		return nil, fmt.Errorf("invalid sort mode: %s", sortMode)
	}
	_, err := DB.Exec(`UPDATE sections SET sort_mode = ?, updated_at = strftime('%s', 'now') WHERE id = ?`, sortMode, id)
	if err != nil {
		return nil, err
	}
	return GetSectionByID(id)
}

func DeleteSection(id int64) error {
	_, err := DB.Exec(`DELETE FROM sections WHERE id = ?`, id)
	return err
}

func MoveSectionUp(id int64) error {
	tx, err := DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var currentOrder int
	var listID int64
	err = tx.QueryRow("SELECT sort_order, list_id FROM sections WHERE id = ?", id).Scan(&currentOrder, &listID)
	if err != nil {
		return err
	}

	if currentOrder == 0 {
		return nil // Already at top
	}

	// Swap with previous section (within the same list)
	_, err = tx.Exec(`
		UPDATE sections SET sort_order = sort_order + 1
		WHERE sort_order = ? AND list_id = ?
	`, currentOrder-1, listID)
	if err != nil {
		return err
	}

	_, err = tx.Exec(`
		UPDATE sections SET sort_order = ? WHERE id = ?
	`, currentOrder-1, id)
	if err != nil {
		return err
	}

	return tx.Commit()
}

func MoveSectionDown(id int64) error {
	tx, err := DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var currentOrder int
	var listID int64
	err = tx.QueryRow("SELECT sort_order, list_id FROM sections WHERE id = ?", id).Scan(&currentOrder, &listID)
	if err != nil {
		return err
	}

	var maxOrder int
	err = tx.QueryRow("SELECT MAX(sort_order) FROM sections WHERE list_id = ?", listID).Scan(&maxOrder)
	if err != nil {
		return err
	}

	if currentOrder >= maxOrder {
		return nil // Already at bottom
	}

	// Swap with next section (within the same list)
	_, err = tx.Exec(`
		UPDATE sections SET sort_order = sort_order - 1
		WHERE sort_order = ? AND list_id = ?
	`, currentOrder+1, listID)
	if err != nil {
		return err
	}

	_, err = tx.Exec(`
		UPDATE sections SET sort_order = ? WHERE id = ?
	`, currentOrder+1, id)
	if err != nil {
		return err
	}

	return tx.Commit()
}

// ==================== ITEMS ====================

// FindItemByNameInSection finds an existing item by name in a section (case-insensitive)
func FindItemByNameInSection(sectionID int64, name string) (*Item, error) {
	var i Item
	err := DB.QueryRow(`
		SELECT id, section_id, name, description, completed, uncertain, COALESCE(quantity, 0), sort_order, created_at, COALESCE(updated_at, 0)
		FROM items
		WHERE section_id = ? AND LOWER(name) = LOWER(?)
		LIMIT 1
	`, sectionID, name).Scan(&i.ID, &i.SectionID, &i.Name, &i.Description, &i.Completed, &i.Uncertain, &i.Quantity, &i.SortOrder, &i.CreatedAt, &i.UpdatedAt)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return &i, nil
}

// ReactivateItem unchecks a completed item and optionally updates description/quantity
func ReactivateItem(id int64, description string, quantity int) (*Item, error) {
	_, err := DB.Exec(`
		UPDATE items SET completed = FALSE, description = ?, quantity = ?, updated_at = strftime('%s', 'now')
		WHERE id = ?
	`, description, quantity, id)
	if err != nil {
		return nil, err
	}
	return GetItemByID(id)
}

func GetItemsBySection(sectionID int64) ([]Item, error) {
	// Look up sort_mode and delegate. Prefer getItemsBySectionWithMode when sort_mode is already known.
	var sortMode string
	if err := DB.QueryRow("SELECT COALESCE(sort_mode, 'manual') FROM sections WHERE id = ?", sectionID).Scan(&sortMode); err != nil {
		sortMode = "manual"
	}
	return getItemsBySectionWithMode(sectionID, sortMode)
}

// getItemsBySectionWithMode returns items for a section using an already-known sort_mode,
// avoiding the extra QueryRow that GetItemsBySection performs.
func getItemsBySectionWithMode(sectionID int64, sortMode string) ([]Item, error) {
	var query string
	switch sortMode {
	case "alphabetical":
		query = `
		SELECT id, section_id, name, description, completed, uncertain, COALESCE(quantity, 0), sort_order, created_at, COALESCE(updated_at, 0)
		FROM items
		WHERE section_id = ?
		ORDER BY completed ASC, name COLLATE NOCASE ASC, id ASC`
	case "alphabetical_desc":
		query = `
		SELECT id, section_id, name, description, completed, uncertain, COALESCE(quantity, 0), sort_order, created_at, COALESCE(updated_at, 0)
		FROM items
		WHERE section_id = ?
		ORDER BY completed ASC, name COLLATE NOCASE DESC, id ASC`
	default:
		query = `
		SELECT id, section_id, name, description, completed, uncertain, COALESCE(quantity, 0), sort_order, created_at, COALESCE(updated_at, 0)
		FROM items
		WHERE section_id = ?
		ORDER BY completed ASC, sort_order ASC, id ASC`
	}

	rows, err := DB.Query(query, sectionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []Item
	for rows.Next() {
		var i Item
		err := rows.Scan(&i.ID, &i.SectionID, &i.Name, &i.Description, &i.Completed, &i.Uncertain, &i.Quantity, &i.SortOrder, &i.CreatedAt, &i.UpdatedAt)
		if err != nil {
			return nil, err
		}
		items = append(items, i)
	}
	return items, nil
}

// CheckAllItems atomically marks all active items in a section as completed
// and returns the exact rows changed by the statement.
func CheckAllItems(sectionID int64) ([]Item, error) {
	rows, err := DB.Query(`
		UPDATE items SET completed = TRUE, updated_at = strftime('%s', 'now')
		WHERE section_id = ? AND completed = FALSE
		RETURNING id, section_id, name, description, completed, uncertain,
		          COALESCE(quantity, 0), sort_order, created_at, COALESCE(updated_at, 0)
	`, sectionID)
	if err != nil {
		return nil, err
	}
	return scanItemRows(rows)
}

// UncheckAllItems atomically marks all completed items in a section as active
// and returns the exact rows changed by the statement.
func UncheckAllItems(sectionID int64) ([]Item, error) {
	rows, err := DB.Query(`
		UPDATE items SET completed = FALSE, updated_at = strftime('%s', 'now')
		WHERE section_id = ? AND completed = TRUE
		RETURNING id, section_id, name, description, completed, uncertain,
		          COALESCE(quantity, 0), sort_order, created_at, COALESCE(updated_at, 0)
	`, sectionID)
	if err != nil {
		return nil, err
	}
	return scanItemRows(rows)
}

func scanItemRows(rows *sql.Rows) ([]Item, error) {
	defer rows.Close()

	var items []Item
	for rows.Next() {
		var item Item
		if err := rows.Scan(
			&item.ID,
			&item.SectionID,
			&item.Name,
			&item.Description,
			&item.Completed,
			&item.Uncertain,
			&item.Quantity,
			&item.SortOrder,
			&item.CreatedAt,
			&item.UpdatedAt,
		); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func GetItemByID(id int64) (*Item, error) {
	var i Item
	err := DB.QueryRow(`
		SELECT id, section_id, name, description, completed, uncertain, COALESCE(quantity, 0), sort_order, created_at, COALESCE(updated_at, 0)
		FROM items WHERE id = ?
	`, id).Scan(&i.ID, &i.SectionID, &i.Name, &i.Description, &i.Completed, &i.Uncertain, &i.Quantity, &i.SortOrder, &i.CreatedAt, &i.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &i, nil
}

func CreateItem(sectionID int64, name, description string, quantity int) (*Item, error) {
	// Get max sort_order for this section
	var maxOrder int
	DB.QueryRow("SELECT COALESCE(MAX(sort_order), -1) FROM items WHERE section_id = ?", sectionID).Scan(&maxOrder)

	result, err := DB.Exec(`
		INSERT INTO items (section_id, name, description, quantity, sort_order) VALUES (?, ?, ?, ?, ?)
	`, sectionID, name, description, quantity, maxOrder+1)
	if err != nil {
		return nil, err
	}

	id, _ := result.LastInsertId()
	return GetItemByID(id)
}

func UpdateItem(id int64, name, description string, quantity int) (*Item, error) {
	_, err := DB.Exec(`
		UPDATE items SET name = ?, description = ?, quantity = ?, updated_at = strftime('%s', 'now') WHERE id = ?
	`, name, description, quantity, id)
	if err != nil {
		return nil, err
	}
	return GetItemByID(id)
}

// AdjustItemQuantity changes an item's quantity atomically.
// If absolute is non-nil, it sets quantity to MAX(0, *absolute).
// Otherwise, it adjusts by delta and clamps the result to MAX(0, current+delta).
// Returns the refreshed item.
func AdjustItemQuantity(id int64, delta int, absolute *int) (*Item, error) {
	var err error
	if absolute != nil {
		value := *absolute
		if value < 0 {
			value = 0
		}
		_, err = DB.Exec(`
			UPDATE items SET quantity = ?, updated_at = strftime('%s', 'now') WHERE id = ?
		`, value, id)
	} else {
		_, err = DB.Exec(`
			UPDATE items SET quantity = MAX(0, COALESCE(quantity, 0) + ?), updated_at = strftime('%s', 'now') WHERE id = ?
		`, delta, id)
	}
	if err != nil {
		return nil, err
	}
	return GetItemByID(id)
}

func DeleteItem(id int64) error {
	_, err := DB.Exec(`DELETE FROM items WHERE id = ?`, id)
	return err
}

// DeleteCompletedItems atomically deletes all completed items from the active
// list and returns the exact rows removed by the statement.
func DeleteCompletedItems(workspaceID int64) ([]Item, error) {
	rows, err := DB.Query(`
		DELETE FROM items WHERE completed = TRUE AND section_id IN (
			SELECT s.id FROM sections s
			JOIN lists l ON l.id = s.list_id
			WHERE l.is_active = TRUE AND l.workspace_id = ?
		)
		RETURNING id, section_id, name, description, completed, uncertain,
		          COALESCE(quantity, 0), sort_order, created_at, COALESCE(updated_at, 0)
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	return scanItemRows(rows)
}

func ToggleItemCompleted(id int64) (*Item, error) {
	_, err := DB.Exec(`UPDATE items SET completed = NOT completed, updated_at = strftime('%s', 'now') WHERE id = ?`, id)
	if err != nil {
		return nil, err
	}
	return GetItemByID(id)
}

// SetItemCompleted makes completion retries safe after a lost HTTP response.
// Unchanged requests preserve updated_at and do not emit another change event.
func SetItemCompleted(id int64, completed bool) (*Item, bool, error) {
	var item Item
	err := DB.QueryRow(`
		UPDATE items SET completed = ?, updated_at = strftime('%s', 'now')
		WHERE id = ? AND completed != ?
		RETURNING id, section_id, name, description, completed, uncertain,
		          COALESCE(quantity, 0), sort_order, created_at, COALESCE(updated_at, 0)
	`, completed, id, completed).Scan(&item.ID, &item.SectionID, &item.Name,
		&item.Description, &item.Completed, &item.Uncertain, &item.Quantity,
		&item.SortOrder, &item.CreatedAt, &item.UpdatedAt)
	if err == sql.ErrNoRows {
		current, readErr := GetItemByID(id)
		return current, false, readErr
	}
	if err != nil {
		return nil, false, err
	}
	return &item, true, nil
}

func ToggleItemUncertain(id int64) (*Item, error) {
	_, err := DB.Exec(`UPDATE items SET uncertain = NOT uncertain, updated_at = strftime('%s', 'now') WHERE id = ?`, id)
	if err != nil {
		return nil, err
	}
	return GetItemByID(id)
}

func MoveItemToSection(id, newSectionID int64) (*Item, error) {
	// Get max sort_order in new section
	var maxOrder int
	DB.QueryRow("SELECT COALESCE(MAX(sort_order), -1) FROM items WHERE section_id = ?", newSectionID).Scan(&maxOrder)

	_, err := DB.Exec(`
		UPDATE items SET section_id = ?, sort_order = ?, updated_at = strftime('%s', 'now') WHERE id = ?
	`, newSectionID, maxOrder+1, id)
	if err != nil {
		return nil, err
	}
	return GetItemByID(id)
}

// MoveItemToSectionAtPosition moves an item to a new section at a specific position among ACTIVE items
func MoveItemToSectionAtPosition(id, newSectionID int64, targetPosition int) (*Item, error) {
	tx, err := DB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	// Verify item exists and get current section
	var currentSectionID int64
	err = tx.QueryRow("SELECT section_id FROM items WHERE id = ?", id).Scan(&currentSectionID)
	if err != nil {
		return nil, err // Item not found
	}

	// If same section, use regular reorder logic instead
	if currentSectionID == newSectionID {
		tx.Rollback()
		return reorderItemInSection(id, targetPosition)
	}

	// Get all ACTIVE items in target section, ordered by sort_order
	rows, err := tx.Query(`
		SELECT id, sort_order FROM items
		WHERE section_id = ? AND completed = FALSE
		ORDER BY sort_order ASC
	`, newSectionID)
	if err != nil {
		return nil, err
	}

	type itemOrder struct {
		id        int64
		sortOrder int
	}
	var activeItems []itemOrder
	for rows.Next() {
		var item itemOrder
		if err := rows.Scan(&item.id, &item.sortOrder); err != nil {
			rows.Close()
			return nil, err
		}
		activeItems = append(activeItems, item)
	}
	rows.Close()

	// Determine the target sort_order
	var targetSortOrder int
	if len(activeItems) == 0 {
		// No active items - check if there are ANY items (completed) and use max+1
		var maxOrder int
		err = tx.QueryRow("SELECT COALESCE(MAX(sort_order), -1) FROM items WHERE section_id = ?", newSectionID).Scan(&maxOrder)
		if err != nil {
			return nil, err
		}
		targetSortOrder = maxOrder + 1
	} else if targetPosition <= 0 {
		// Insert at beginning - use sort_order less than first
		targetSortOrder = activeItems[0].sortOrder
	} else if targetPosition >= len(activeItems) {
		// Insert at end - use sort_order greater than last active
		targetSortOrder = activeItems[len(activeItems)-1].sortOrder + 1
	} else {
		// Insert in middle - use sort_order of item at target position
		targetSortOrder = activeItems[targetPosition].sortOrder
	}

	// Shift all items with sort_order >= targetSortOrder up by 1
	_, err = tx.Exec(`
		UPDATE items SET sort_order = sort_order + 1
		WHERE section_id = ? AND sort_order >= ?
	`, newSectionID, targetSortOrder)
	if err != nil {
		return nil, err
	}

	// Move the item to new section with target sort_order
	_, err = tx.Exec(`
		UPDATE items SET section_id = ?, sort_order = ?, updated_at = strftime('%s', 'now')
		WHERE id = ?
	`, newSectionID, targetSortOrder, id)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	return GetItemByID(id)
}

// reorderItemInSection moves an item to a specific position within its current section
func reorderItemInSection(id int64, targetPosition int) (*Item, error) {
	tx, err := DB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	// Get item's current section and sort_order
	var sectionID int64
	var currentSortOrder int
	err = tx.QueryRow("SELECT section_id, sort_order FROM items WHERE id = ?", id).Scan(&sectionID, &currentSortOrder)
	if err != nil {
		return nil, err
	}

	// Get all ACTIVE items in section (excluding the moved item), ordered by sort_order
	rows, err := tx.Query(`
		SELECT id, sort_order FROM items
		WHERE section_id = ? AND completed = FALSE AND id != ?
		ORDER BY sort_order ASC
	`, sectionID, id)
	if err != nil {
		return nil, err
	}

	type itemOrder struct {
		id        int64
		sortOrder int
	}
	var otherItems []itemOrder
	for rows.Next() {
		var item itemOrder
		if err := rows.Scan(&item.id, &item.sortOrder); err != nil {
			rows.Close()
			return nil, err
		}
		otherItems = append(otherItems, item)
	}
	rows.Close()

	// Clamp target position
	if targetPosition < 0 {
		targetPosition = 0
	}
	if targetPosition > len(otherItems) {
		targetPosition = len(otherItems)
	}

	// Renumber all active items with moved item at target position
	newOrder := 0
	for i, item := range otherItems {
		if i == targetPosition {
			// Insert moved item here
			_, err = tx.Exec("UPDATE items SET sort_order = ? WHERE id = ?", newOrder, id)
			if err != nil {
				return nil, err
			}
			newOrder++
		}
		_, err = tx.Exec("UPDATE items SET sort_order = ? WHERE id = ?", newOrder, item.id)
		if err != nil {
			return nil, err
		}
		newOrder++
	}

	// If target is at end
	if targetPosition >= len(otherItems) {
		_, err = tx.Exec("UPDATE items SET sort_order = ? WHERE id = ?", newOrder, id)
		if err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	return GetItemByID(id)
}

func MoveItemUp(id int64) error {
	tx, err := DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var sectionID int64
	var sortOrder int
	err = tx.QueryRow("SELECT section_id, sort_order FROM items WHERE id = ?", id).Scan(&sectionID, &sortOrder)
	if err != nil {
		return err
	}

	// Find previous item (closest smaller sort_order) - handles non-contiguous sort_order
	var prevID int64
	var prevSortOrder int
	err = tx.QueryRow(`
		SELECT id, sort_order FROM items
		WHERE section_id = ? AND sort_order < ?
		ORDER BY sort_order DESC
		LIMIT 1
	`, sectionID, sortOrder).Scan(&prevID, &prevSortOrder)

	if err == sql.ErrNoRows {
		return nil // Already at top
	}
	if err != nil {
		return err
	}

	// Swap sort_order values
	_, err = tx.Exec("UPDATE items SET sort_order = ? WHERE id = ?", sortOrder, prevID)
	if err != nil {
		return err
	}
	_, err = tx.Exec("UPDATE items SET sort_order = ? WHERE id = ?", prevSortOrder, id)
	if err != nil {
		return err
	}

	return tx.Commit()
}

func MoveItemDown(id int64) error {
	tx, err := DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var sectionID int64
	var sortOrder int
	err = tx.QueryRow("SELECT section_id, sort_order FROM items WHERE id = ?", id).Scan(&sectionID, &sortOrder)
	if err != nil {
		return err
	}

	// Find next item (closest larger sort_order) - handles non-contiguous sort_order
	var nextID int64
	var nextSortOrder int
	err = tx.QueryRow(`
		SELECT id, sort_order FROM items
		WHERE section_id = ? AND sort_order > ?
		ORDER BY sort_order ASC
		LIMIT 1
	`, sectionID, sortOrder).Scan(&nextID, &nextSortOrder)

	if err == sql.ErrNoRows {
		return nil // Already at bottom
	}
	if err != nil {
		return err
	}

	// Swap sort_order values
	_, err = tx.Exec("UPDATE items SET sort_order = ? WHERE id = ?", sortOrder, nextID)
	if err != nil {
		return err
	}
	_, err = tx.Exec("UPDATE items SET sort_order = ? WHERE id = ?", nextSortOrder, id)
	if err != nil {
		return err
	}

	return tx.Commit()
}

// ==================== SESSIONS ====================

func CreateSession(id string, expiresAt int64) error {
	_, err := DB.Exec(`INSERT INTO sessions (id, expires_at) VALUES (?, ?)`, id, expiresAt)
	return err
}

func GetSession(id string) (*Session, error) {
	var s Session
	err := DB.QueryRow(`SELECT id, expires_at, COALESCE(user_id, 0), COALESCE(workspace_id, 0) FROM sessions WHERE id = ?`, id).
		Scan(&s.ID, &s.ExpiresAt, &s.UserID, &s.WorkspaceID)
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func DeleteSession(id string) error {
	_, err := DB.Exec(`DELETE FROM sessions WHERE id = ?`, id)
	return err
}

func CleanExpiredSessions() error {
	_, err := DB.Exec(`DELETE FROM sessions WHERE expires_at < ?`, time.Now().Unix())
	return err
}

// ==================== STATS ====================

type Stats struct {
	TotalItems     int `json:"total_items"`
	CompletedItems int `json:"completed_items"`
	Percentage     int `json:"percentage"`
}

func GetStats(workspaceID int64) Stats {
	activeList, err := GetActiveList(workspaceID)
	if err != nil {
		// Fallback to the stats of every item in the workspace
		return getWorkspaceStats(workspaceID)
	}
	return GetListStats(activeList.ID)
}

// getWorkspaceStats returns stats for all items of a workspace (fallback) using a single aggregated query.
func getWorkspaceStats(workspaceID int64) Stats {
	var stats Stats
	DB.QueryRow(`
		SELECT COUNT(*), COALESCE(SUM(CASE WHEN i.completed = TRUE THEN 1 ELSE 0 END), 0)
		FROM items i JOIN sections s ON s.id = i.section_id JOIN lists l ON l.id = s.list_id
		WHERE l.workspace_id = ?
	`, workspaceID).Scan(&stats.TotalItems, &stats.CompletedItems)
	if stats.TotalItems > 0 {
		stats.Percentage = (stats.CompletedItems * 100) / stats.TotalItems
	}
	return stats
}

// ==================== SECTION STATS ====================

type SectionStats struct {
	TotalItems     int `json:"total_items"`
	CompletedItems int `json:"completed_items"`
	Percentage     int `json:"percentage"`
}

func GetSectionStats(sectionID int64) SectionStats {
	var stats SectionStats
	DB.QueryRow(`
		SELECT COUNT(*), COALESCE(SUM(CASE WHEN completed = TRUE THEN 1 ELSE 0 END), 0)
		FROM items WHERE section_id = ?
	`, sectionID).Scan(&stats.TotalItems, &stats.CompletedItems)
	if stats.TotalItems > 0 {
		stats.Percentage = (stats.CompletedItems * 100) / stats.TotalItems
	}
	return stats
}

// ==================== BATCH DELETE SECTIONS ====================

func DeleteSections(ids []int64) error {
	tx, err := DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, id := range ids {
		_, err := tx.Exec("DELETE FROM sections WHERE id = ?", id)
		if err != nil {
			return err
		}
	}

	return tx.Commit()
}

// ==================== ITEM HISTORY (Auto-completion) ====================

type ItemSuggestion struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	LastSectionID   int64  `json:"last_section_id"`
	LastSectionName string `json:"last_section_name"`
	UsageCount      int    `json:"usage_count"`
}

// Unassigned products count towards suggestions but their list name must
// never be learned as a section to create on another list.
const saveItemHistorySQL = `
	INSERT INTO item_history (workspace_id, name, last_section_id, usage_count)
	VALUES (?, ?, (SELECT id FROM sections WHERE id = ? AND NOT is_temporary), 1)
	ON CONFLICT(workspace_id, name COLLATE NOCASE) DO UPDATE SET
		last_section_id = COALESCE(excluded.last_section_id, item_history.last_section_id),
		usage_count = usage_count + 1,
		last_used_at = strftime('%s', 'now')`

// SaveItemHistory saves or updates item name in history for auto-completion
func SaveItemHistory(workspaceID int64, name string, sectionID int64) error {
	_, err := DB.Exec(saveItemHistorySQL, workspaceID, name, sectionID)
	return err
}

// SaveItemHistoryWithCount saves item history with a specific usage count (used for import)
func SaveItemHistoryWithCount(workspaceID int64, name string, sectionID int64, usageCount int) error {
	_, err := DB.Exec(`
		INSERT INTO item_history (workspace_id, name, last_section_id, usage_count, last_used_at)
		VALUES (?, ?, ?, ?, strftime('%s', 'now'))
		ON CONFLICT(workspace_id, name COLLATE NOCASE) DO UPDATE SET
			last_section_id = CASE WHEN excluded.last_section_id > 0 THEN excluded.last_section_id ELSE last_section_id END,
			usage_count = CASE WHEN excluded.usage_count > usage_count THEN excluded.usage_count ELSE usage_count END,
			last_used_at = strftime('%s', 'now')
	`, workspaceID, name, sectionID, usageCount)
	return err
}

// SaveItemHistoryWithCountTx saves item history with a specific usage count within a transaction
func SaveItemHistoryWithCountTx(tx *sql.Tx, workspaceID int64, name string, sectionID int64, usageCount int) error {
	_, err := tx.Exec(`
		INSERT INTO item_history (workspace_id, name, last_section_id, usage_count, last_used_at)
		VALUES (?, ?, ?, ?, strftime('%s', 'now'))
		ON CONFLICT(workspace_id, name COLLATE NOCASE) DO UPDATE SET
			last_section_id = CASE WHEN excluded.last_section_id > 0 THEN excluded.last_section_id ELSE last_section_id END,
			usage_count = CASE WHEN excluded.usage_count > usage_count THEN excluded.usage_count ELSE usage_count END,
			last_used_at = strftime('%s', 'now')
	`, workspaceID, name, sectionID, usageCount)
	return err
}

// SaveImportedItemHistoryTx also remembers the name of a section absent from the workspace.
func SaveImportedItemHistoryTx(tx *sql.Tx, workspaceID int64, name, sectionName string, usageCount int) error {
	sectionID := GetSectionIDByNameTx(tx, workspaceID, sectionName)
	if err := SaveItemHistoryWithCountTx(tx, workspaceID, name, sectionID, usageCount); err != nil {
		return err
	}
	if sectionID != 0 || sectionName == "" {
		return nil
	}
	_, err := tx.Exec(`UPDATE item_history SET last_section_name = ?
		WHERE workspace_id = ? AND name = ? AND COALESCE(last_section_id, 0) = 0`, sectionName, workspaceID, name)
	return err
}

// levenshteinDistance calculates the edit distance between two strings using
// a rolling two-row buffer: O(min(len(s1), len(s2))) memory instead of O(n*m).
func levenshteinDistance(s1, s2 string) int {
	s1 = strings.ToLower(s1)
	s2 = strings.ToLower(s2)

	if len(s1) == 0 {
		return len(s2)
	}
	if len(s2) == 0 {
		return len(s1)
	}

	// Ensure s2 is the shorter string so the rolling rows are as small as possible.
	if len(s1) < len(s2) {
		s1, s2 = s2, s1
	}

	prev := make([]int, len(s2)+1)
	curr := make([]int, len(s2)+1)
	for j := range prev {
		prev[j] = j
	}

	for i := 1; i <= len(s1); i++ {
		curr[0] = i
		for j := 1; j <= len(s2); j++ {
			cost := 1
			if s1[i-1] == s2[j-1] {
				cost = 0
			}
			curr[j] = min(
				prev[j]+1,      // deletion
				curr[j-1]+1,    // insertion
				prev[j-1]+cost, // substitution
			)
		}
		prev, curr = curr, prev
	}

	return prev[len(s2)]
}

// scoreSuggestion calculates a match score (higher is better)
func scoreSuggestion(name, query string) int {
	nameLower := strings.ToLower(name)
	queryLower := strings.ToLower(query)

	// Exact match: highest score
	if nameLower == queryLower {
		return 1000
	}

	// Prefix match: high score
	if strings.HasPrefix(nameLower, queryLower) {
		return 500
	}

	// Contains match: medium score
	if strings.Contains(nameLower, queryLower) {
		return 200
	}

	// Fuzzy match: score based on Levenshtein distance
	// Only consider if query is at least 3 chars and distance is reasonable
	if len(query) >= 3 {
		distance := levenshteinDistance(nameLower, queryLower)
		maxDistance := len(query) / 2 // Allow ~50% typos

		if distance <= maxDistance {
			return 100 - distance*20 // Lower score for more typos
		}

		// Also check if any word in the name fuzzy matches
		words := strings.Fields(nameLower)
		for _, word := range words {
			wordDist := levenshteinDistance(word, queryLower)
			if wordDist <= maxDistance {
				return 80 - wordDist*15
			}
		}
	}

	return 0 // No match
}

// GetItemSuggestions returns item name suggestions matching the query with fuzzy matching
func GetItemSuggestions(workspaceID int64, query string, limit int) ([]ItemSuggestion, error) {
	return GetItemSuggestionsPage(workspaceID, query, limit, 0)
}

func GetItemSuggestionsPage(workspaceID int64, query string, limit, offset int) ([]ItemSuggestion, error) {
	if limit <= 0 {
		limit = 10
	}

	rows, err := DB.Query(`
		SELECT h.id, h.name, COALESCE(h.last_section_id, 0), h.last_section_name, h.usage_count
		FROM item_history h
		WHERE h.workspace_id = ?
		ORDER BY h.usage_count DESC, h.last_used_at DESC, h.id ASC
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type scoredSuggestion struct {
		suggestion ItemSuggestion
		score      int
	}

	var scored []scoredSuggestion
	for rows.Next() {
		var s ItemSuggestion
		if err := rows.Scan(&s.ID, &s.Name, &s.LastSectionID, &s.LastSectionName, &s.UsageCount); err != nil {
			return nil, err
		}

		score := scoreSuggestion(s.Name, query)
		if score > 0 {
			// Boost score slightly by usage count
			score += s.UsageCount / 10
			scored = append(scored, scoredSuggestion{s, score})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Sort by score (descending), then by usage_count (descending)
	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].suggestion.UsageCount > scored[j].suggestion.UsageCount
	})

	offset = max(0, offset)
	if offset >= len(scored) {
		return nil, nil
	}
	page := scored[offset : offset+min(limit, len(scored)-offset)]
	suggestions := make([]ItemSuggestion, 0, len(page))
	for _, entry := range page {
		suggestions = append(suggestions, entry.suggestion)
	}

	return suggestions, nil
}

// GetAllItemSuggestions returns all item suggestions for offline cache
func GetAllItemSuggestions(workspaceID int64, limit int) ([]ItemSuggestion, error) {
	if limit <= 0 {
		limit = 100
	}

	rows, err := DB.Query(`
		SELECT h.id, h.name, COALESCE(h.last_section_id, 0), h.last_section_name, h.usage_count
		FROM item_history h
		WHERE h.workspace_id = ?
		ORDER BY h.usage_count DESC, h.last_used_at DESC
		LIMIT ?
	`, workspaceID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var suggestions []ItemSuggestion
	for rows.Next() {
		var s ItemSuggestion
		if err := rows.Scan(&s.ID, &s.Name, &s.LastSectionID, &s.LastSectionName, &s.UsageCount); err != nil {
			return nil, err
		}
		suggestions = append(suggestions, s)
	}
	return suggestions, nil
}

// HistoryItem represents an item from history with ID for management
type HistoryItem struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	LastSectionID   int64  `json:"last_section_id"`
	LastSectionName string `json:"last_section_name"`
	UsageCount      int    `json:"usage_count"`
}

// GetItemHistoryList returns all history items for management UI
func GetItemHistoryList(workspaceID int64) ([]HistoryItem, error) {
	rows, err := DB.Query(`
		SELECT h.id, h.name, COALESCE(h.last_section_id, 0), h.last_section_name, h.usage_count
		FROM item_history h
		WHERE h.workspace_id = ?
		ORDER BY h.usage_count DESC, h.last_used_at DESC
		LIMIT 100
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []HistoryItem
	for rows.Next() {
		var h HistoryItem
		if err := rows.Scan(&h.ID, &h.Name, &h.LastSectionID, &h.LastSectionName, &h.UsageCount); err != nil {
			return nil, err
		}
		items = append(items, h)
	}
	return items, nil
}

// DeleteItemHistory deletes a single item from history
func DeleteItemHistory(workspaceID, id int64) error {
	result, err := DB.Exec("DELETE FROM item_history WHERE id = ? AND workspace_id = ?", id, workspaceID)
	if err != nil {
		return err
	}
	rows, _ := result.RowsAffected()
	if rows == 0 {
		return fmt.Errorf("history item not found")
	}
	return nil
}

// DeleteItemHistoryBatch deletes multiple items from history
func DeleteItemHistoryBatch(workspaceID int64, ids []int64) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}

	// Build placeholders
	placeholders := make([]string, len(ids))
	args := make([]interface{}, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args[i] = id
	}

	query := fmt.Sprintf("DELETE FROM item_history WHERE workspace_id = ? AND id IN (%s)", strings.Join(placeholders, ","))
	result, err := DB.Exec(query, append([]interface{}{workspaceID}, args...)...)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// ==================== TEMPLATES ====================

// GetAllTemplates returns all templates with their items.
func GetAllTemplates(workspaceID int64) ([]Template, error) {
	rows, err := DB.Query(`
		SELECT id, name, description, sort_order, created_at, COALESCE(updated_at, 0)
		FROM templates
		WHERE workspace_id = ?
		ORDER BY sort_order ASC
	`, workspaceID)
	if err != nil {
		return nil, err
	}

	var templates []Template
	func() {
		defer rows.Close()
		for rows.Next() {
			var t Template
			if err = rows.Scan(&t.ID, &t.Name, &t.Description, &t.SortOrder, &t.CreatedAt, &t.UpdatedAt); err != nil {
				return
			}
			templates = append(templates, t)
		}
		err = rows.Err()
	}()
	if err != nil {
		return nil, err
	}

	// Nested queries run after the outer result set is closed (MaxOpenConns=1).
	for i := range templates {
		templates[i].Items, err = GetTemplateItems(templates[i].ID)
		if err != nil {
			return nil, err
		}
	}
	return templates, nil
}

// GetTemplateByID returns a single template by ID with items
func GetTemplateByID(id int64) (*Template, error) {
	var t Template
	err := DB.QueryRow(`
		SELECT id, name, description, sort_order, created_at, COALESCE(updated_at, 0)
		FROM templates WHERE id = ?
	`, id).Scan(&t.ID, &t.Name, &t.Description, &t.SortOrder, &t.CreatedAt, &t.UpdatedAt)
	if err != nil {
		return nil, err
	}
	t.Items, err = GetTemplateItems(t.ID)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// GetTemplateItems returns all items for a template
func GetTemplateItems(templateID int64) ([]TemplateItem, error) {
	rows, err := DB.Query(`
		SELECT id, template_id, section_name, name, description, sort_order, created_at
		FROM template_items
		WHERE template_id = ?
		ORDER BY section_name ASC, sort_order ASC
	`, templateID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []TemplateItem
	for rows.Next() {
		var ti TemplateItem
		err := rows.Scan(&ti.ID, &ti.TemplateID, &ti.SectionName, &ti.Name, &ti.Description, &ti.SortOrder, &ti.CreatedAt)
		if err != nil {
			return nil, err
		}
		items = append(items, ti)
	}
	return items, nil
}

// CreateTemplate creates a new template
func CreateTemplate(workspaceID int64, name, description string) (*Template, error) {
	var maxOrder int
	DB.QueryRow("SELECT COALESCE(MAX(sort_order), -1) FROM templates WHERE workspace_id = ?", workspaceID).Scan(&maxOrder)

	result, err := DB.Exec(`
		INSERT INTO templates (name, description, sort_order, workspace_id) VALUES (?, ?, ?, ?)
	`, name, description, maxOrder+1, workspaceID)
	if err != nil {
		return nil, err
	}

	id, _ := result.LastInsertId()
	return GetTemplateByID(id)
}

// UpdateTemplate updates a template's name and description
func UpdateTemplate(id int64, name, description string) (*Template, error) {
	_, err := DB.Exec(`
		UPDATE templates SET name = ?, description = ?, updated_at = strftime('%s', 'now') WHERE id = ?
	`, name, description, id)
	if err != nil {
		return nil, err
	}
	return GetTemplateByID(id)
}

// DeleteTemplate deletes a template and all its items
func DeleteTemplate(id int64) error {
	_, err := DB.Exec(`DELETE FROM templates WHERE id = ?`, id)
	return err
}

// AddTemplateItem adds an item to a template
func AddTemplateItem(templateID int64, sectionName, name, description string) (*TemplateItem, error) {
	var maxOrder int
	DB.QueryRow("SELECT COALESCE(MAX(sort_order), -1) FROM template_items WHERE template_id = ?", templateID).Scan(&maxOrder)

	result, err := DB.Exec(`
		INSERT INTO template_items (template_id, section_name, name, description, sort_order)
		VALUES (?, ?, ?, ?, ?)
	`, templateID, sectionName, name, description, maxOrder+1)
	if err != nil {
		return nil, err
	}

	id, _ := result.LastInsertId()
	return GetTemplateItemByID(id)
}

// GetTemplateItemByID returns a single template item by ID
func GetTemplateItemByID(id int64) (*TemplateItem, error) {
	var ti TemplateItem
	err := DB.QueryRow(`
		SELECT id, template_id, section_name, name, description, sort_order, created_at
		FROM template_items WHERE id = ?
	`, id).Scan(&ti.ID, &ti.TemplateID, &ti.SectionName, &ti.Name, &ti.Description, &ti.SortOrder, &ti.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &ti, nil
}

// UpdateTemplateItem updates a template item
func UpdateTemplateItem(id int64, sectionName, name, description string) (*TemplateItem, error) {
	_, err := DB.Exec(`
		UPDATE template_items SET section_name = ?, name = ?, description = ? WHERE id = ?
	`, sectionName, name, description, id)
	if err != nil {
		return nil, err
	}
	return GetTemplateItemByID(id)
}

// DeleteTemplateItem deletes a template item
func DeleteTemplateItem(id int64) error {
	_, err := DB.Exec(`DELETE FROM template_items WHERE id = ?`, id)
	return err
}

// ApplyTemplateToList applies a template to a list (adds items from template)
func ApplyTemplateToList(templateID, listID int64) error {
	template, err := GetTemplateByID(templateID)
	if err != nil {
		return err
	}

	tx, err := DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var workspaceID int64
	if err := tx.QueryRow(`SELECT workspace_id FROM lists WHERE id = ?`, listID).Scan(&workspaceID); err != nil {
		return err
	}

	// Group items by section name
	sectionItems := make(map[string][]TemplateItem)
	for _, item := range template.Items {
		sectionItems[item.SectionName] = append(sectionItems[item.SectionName], item)
	}

	// For each section in template
	for sectionName, items := range sectionItems {
		// Find or create section in target list
		var sectionID int64
		err := tx.QueryRow(`
			SELECT id FROM sections WHERE list_id = ? AND name = ? COLLATE NOCASE AND NOT is_temporary
		`, listID, sectionName).Scan(&sectionID)

		if err != nil {
			// Section doesn't exist, create it
			var maxOrder int
			tx.QueryRow("SELECT COALESCE(MAX(sort_order), -1) FROM sections WHERE list_id = ?", listID).Scan(&maxOrder)

			result, err := tx.Exec(`
				INSERT INTO sections (name, sort_order, list_id) VALUES (?, ?, ?)
			`, sectionName, maxOrder+1, listID)
			if err != nil {
				return err
			}
			sectionID, _ = result.LastInsertId()
		}

		// Add items to section
		for _, item := range items {
			var maxItemOrder int
			tx.QueryRow("SELECT COALESCE(MAX(sort_order), -1) FROM items WHERE section_id = ?", sectionID).Scan(&maxItemOrder)

			_, err := tx.Exec(`
				INSERT INTO items (section_id, name, description, sort_order)
				VALUES (?, ?, ?, ?)
			`, sectionID, item.Name, item.Description, maxItemOrder+1)
			if err != nil {
				return err
			}

			// Save to item history
			if _, err := tx.Exec(`
				INSERT INTO item_history (workspace_id, name, last_section_id, usage_count, last_used_at)
				VALUES (?, ?, ?, 1, strftime('%s', 'now'))
				ON CONFLICT(workspace_id, name COLLATE NOCASE) DO UPDATE SET
					last_section_id = excluded.last_section_id,
					usage_count = usage_count + 1,
					last_used_at = strftime('%s', 'now')
			`, workspaceID, item.Name, sectionID); err != nil {
				return err
			}
		}
	}

	return tx.Commit()
}

// CreateTemplateFromList creates a template from an existing list
func CreateTemplateFromList(workspaceID, listID int64, templateName, templateDescription string) (*Template, error) {
	sections, err := GetSectionsByList(listID)
	if err != nil {
		return nil, err
	}

	tx, err := DB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	// Create template
	var maxOrder int
	if err := tx.QueryRow("SELECT COALESCE(MAX(sort_order), -1) FROM templates WHERE workspace_id = ?", workspaceID).Scan(&maxOrder); err != nil {
		return nil, err
	}

	result, err := tx.Exec(`
		INSERT INTO templates (name, description, sort_order, workspace_id) VALUES (?, ?, ?, ?)
	`, templateName, templateDescription, maxOrder+1, workspaceID)
	if err != nil {
		return nil, err
	}
	templateID, _ := result.LastInsertId()

	// Add items from list sections
	itemOrder := 0
	for _, section := range sections {
		for _, item := range section.Items {
			if !item.Completed { // Only add non-completed items
				_, err := tx.Exec(`
					INSERT INTO template_items (template_id, section_name, name, description, sort_order)
					VALUES (?, ?, ?, ?, ?)
				`, templateID, section.Name, item.Name, item.Description, itemOrder)
				if err != nil {
					return nil, err
				}
				itemOrder++
			}
		}
	}

	err = tx.Commit()
	if err != nil {
		return nil, err
	}

	return GetTemplateByID(templateID)
}

// ==================== TRANSACTION HELPERS (for batch API) ====================

// CreateTemplateTx creates a template within an existing transaction.
func CreateTemplateTx(tx *sql.Tx, workspaceID int64, name, description string) (*Template, error) {
	var maxOrder int
	if err := tx.QueryRow("SELECT COALESCE(MAX(sort_order), -1) FROM templates WHERE workspace_id = ?", workspaceID).Scan(&maxOrder); err != nil {
		return nil, err
	}

	result, err := tx.Exec(`
		INSERT INTO templates (name, description, sort_order, workspace_id) VALUES (?, ?, ?, ?)
	`, name, description, maxOrder+1, workspaceID)
	if err != nil {
		return nil, err
	}

	id, err := result.LastInsertId()
	if err != nil {
		return nil, err
	}

	var template Template
	err = tx.QueryRow(`
		SELECT id, name, description, sort_order, created_at, COALESCE(updated_at, 0)
		FROM templates WHERE id = ?
	`, id).Scan(
		&template.ID,
		&template.Name,
		&template.Description,
		&template.SortOrder,
		&template.CreatedAt,
		&template.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	template.Items = []TemplateItem{}
	return &template, nil
}

// AddTemplateItemTx adds an item to a template within an existing transaction.
func AddTemplateItemTx(tx *sql.Tx, templateID int64, sectionName, name, description string) (*TemplateItem, error) {
	var maxOrder int
	if err := tx.QueryRow(
		"SELECT COALESCE(MAX(sort_order), -1) FROM template_items WHERE template_id = ?",
		templateID,
	).Scan(&maxOrder); err != nil {
		return nil, err
	}

	result, err := tx.Exec(`
		INSERT INTO template_items (template_id, section_name, name, description, sort_order)
		VALUES (?, ?, ?, ?, ?)
	`, templateID, sectionName, name, description, maxOrder+1)
	if err != nil {
		return nil, err
	}

	id, err := result.LastInsertId()
	if err != nil {
		return nil, err
	}

	var item TemplateItem
	err = tx.QueryRow(`
		SELECT id, template_id, section_name, name, description, sort_order, created_at
		FROM template_items WHERE id = ?
	`, id).Scan(
		&item.ID,
		&item.TemplateID,
		&item.SectionName,
		&item.Name,
		&item.Description,
		&item.SortOrder,
		&item.CreatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &item, nil
}

// CreateListTx creates a list within a transaction
func CreateListTx(tx *sql.Tx, workspaceID int64, name, icon string) (*List, error) {
	var maxOrder int
	tx.QueryRow("SELECT COALESCE(MAX(sort_order), -1) FROM lists WHERE workspace_id = ?", workspaceID).Scan(&maxOrder)

	if icon == "" {
		icon = "🛒"
	}

	result, err := tx.Exec(`
		INSERT INTO lists (name, icon, sort_order, is_active, workspace_id) VALUES (?, ?, ?, FALSE, ?)
	`, name, icon, maxOrder+1, workspaceID)
	if err != nil {
		return nil, err
	}

	id, _ := result.LastInsertId()

	var l List
	err = tx.QueryRow(`
		SELECT id, name, COALESCE(icon, '🛒'), sort_order, is_active, created_at, COALESCE(updated_at, 0)
		FROM lists WHERE id = ?
	`, id).Scan(&l.ID, &l.Name, &l.Icon, &l.SortOrder, &l.IsActive, &l.CreatedAt, &l.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &l, nil
}

// GetOrCreateTemporarySectionTx resolves an unassigned item in the same
// transaction that inserts it. The caller has already checked list ownership.
// A queued offline add still belongs here if somebody has since set up aisles.
func GetOrCreateTemporarySectionTx(tx *sql.Tx, listID int64) (int64, error) {
	var id int64
	err := tx.QueryRow("SELECT id FROM sections WHERE list_id = ? AND is_temporary", listID).Scan(&id)
	if err == sql.ErrNoRows {
		err = tx.QueryRow(`
			INSERT INTO sections (list_id, name, sort_order, is_temporary)
			SELECT id, name, -1, TRUE FROM lists WHERE id = ? AND name != '[HISTORY]'
			RETURNING id
		`, listID).Scan(&id)
	}
	return id, err
}

// CreateSectionForListTx creates a section within a transaction
func CreateSectionForListTx(tx *sql.Tx, listID int64, name string, sortOrder int) (*Section, error) {
	result, err := tx.Exec(`
		INSERT INTO sections (name, sort_order, list_id) VALUES (?, ?, ?)
	`, name, sortOrder, listID)
	if err != nil {
		return nil, err
	}

	id, _ := result.LastInsertId()

	var s Section
	err = tx.QueryRow(`
		SELECT id, list_id, name, sort_order, COALESCE(sort_mode, 'manual'), created_at, COALESCE(updated_at, 0)
		FROM sections WHERE id = ?
	`, id).Scan(&s.ID, &s.ListID, &s.Name, &s.SortOrder, &s.SortMode, &s.CreatedAt, &s.UpdatedAt)
	if err != nil {
		return nil, err
	}
	s.Items = []Item{}
	return &s, nil
}

// CreateItemTx creates an item within a transaction
func CreateItemTx(tx *sql.Tx, sectionID int64, name, description string, quantity, sortOrder int) (*Item, error) {
	result, err := tx.Exec(`
		INSERT INTO items (section_id, name, description, quantity, sort_order) VALUES (?, ?, ?, ?, ?)
	`, sectionID, name, description, quantity, sortOrder)
	if err != nil {
		return nil, err
	}

	id, _ := result.LastInsertId()

	var i Item
	err = tx.QueryRow(`
		SELECT id, section_id, name, description, completed, uncertain, COALESCE(quantity, 0), sort_order, created_at, COALESCE(updated_at, 0)
		FROM items WHERE id = ?
	`, id).Scan(&i.ID, &i.SectionID, &i.Name, &i.Description, &i.Completed, &i.Uncertain, &i.Quantity, &i.SortOrder, &i.CreatedAt, &i.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &i, nil
}

// SaveItemHistoryTx saves item name to history within a transaction
func SaveItemHistoryTx(tx *sql.Tx, workspaceID int64, name string, sectionID int64) {
	tx.Exec(saveItemHistorySQL, workspaceID, name, sectionID)
}

// GetMaxSectionOrderTx gets max sort_order for sections in a list within a transaction
func GetMaxSectionOrderTx(tx *sql.Tx, listID int64) int {
	var maxOrder int
	tx.QueryRow("SELECT COALESCE(MAX(sort_order), -1) FROM sections WHERE list_id = ?", listID).Scan(&maxOrder)
	return maxOrder
}

// GetMaxItemOrderTx gets max sort_order for items in a section within a transaction
func GetMaxItemOrderTx(tx *sql.Tx, sectionID int64) int {
	var maxOrder int
	tx.QueryRow("SELECT COALESCE(MAX(sort_order), -1) FROM items WHERE section_id = ?", sectionID).Scan(&maxOrder)
	return maxOrder
}

// GetSectionIDByNameTx finds a section ID by name (case-insensitive) within one workspace
// Returns 0 if section not found
func GetSectionIDByNameTx(tx *sql.Tx, workspaceID int64, sectionName string) int64 {
	if sectionName == "" {
		return 0
	}

	var sectionID int64
	err := tx.QueryRow(`
		SELECT s.id FROM sections s
		JOIN lists l ON l.id = s.list_id
		WHERE s.name = ? COLLATE NOCASE AND l.workspace_id = ? AND NOT s.is_temporary
		ORDER BY s.id
		LIMIT 1
	`, sectionName, workspaceID).Scan(&sectionID)

	if err != nil {
		return 0
	}
	return sectionID
}

// GetSectionNameForItem finds the section name where an item currently exists
// Used as fallback when last_section_id is not set in history
func GetSectionNameForItem(workspaceID int64, itemName string) string {
	var sectionName string
	err := DB.QueryRow(`
		SELECT s.name FROM items i
		JOIN sections s ON i.section_id = s.id
		JOIN lists l ON l.id = s.list_id
		WHERE i.name = ? COLLATE NOCASE AND l.workspace_id = ? AND NOT s.is_temporary
		LIMIT 1
	`, itemName, workspaceID).Scan(&sectionName)

	if err != nil {
		return ""
	}
	return sectionName
}

// ==================== DATABASE CLEAR ====================
