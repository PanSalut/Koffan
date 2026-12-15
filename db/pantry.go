package db

import (
	"database/sql"
	"errors"
	"log"
	"math"
	"time"

	"github.com/google/uuid"
)

// PantryDateLayout is how expiration dates are stored and sent by <input type="date">.
const PantryDateLayout = "2006-01-02"

// Pantry item statuses, most urgent first.
const (
	PantryEmpty   = "empty"   // nothing left
	PantryExpired = "expired" // past its expiration date
	PantrySoon    = "soon"    // expires within the "soon" window
	PantryOK      = "ok"
)

// PantryItem is food a household has at home. A product exists once per
// workspace; buying it again restocks the same row, so HistoricQuantity is
// everything ever bought and AvailableQuantity is what is left.
type PantryItem struct {
	ID                string `json:"id"`
	WorkspaceID       int64  `json:"-"`
	Holder            string `json:"holder"`
	Name              string `json:"name"`
	HistoricQuantity  int    `json:"historic_quantity"`
	AvailableQuantity int    `json:"available_quantity"`
	ExpiresOn         string `json:"expires_on"`
	Dismissed         bool   `json:"dismissed"`
	Purchases         int    `json:"purchases"` // how many times it was bought
}

// UsualQuantity is how much the household buys at once, on average.
func (p PantryItem) UsualQuantity() int {
	if p.Purchases < 1 || p.HistoricQuantity < 1 {
		return 1
	}
	return int(math.Round(float64(p.HistoricQuantity) / float64(p.Purchases)))
}

var ErrPantryNotFound = errors.New("pantry item not found")

func migratePantry() {
	_, err := DB.Exec(`
		CREATE TABLE IF NOT EXISTS pantry_items (
			id TEXT PRIMARY KEY,
			workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
			holder TEXT NOT NULL DEFAULT '',
			name TEXT NOT NULL COLLATE NOCASE,
			historic_quantity INTEGER NOT NULL DEFAULT 0,
			available_quantity INTEGER NOT NULL DEFAULT 0,
			expires_on TEXT NOT NULL,
			dismissed BOOLEAN NOT NULL DEFAULT FALSE,
			purchases INTEGER NOT NULL DEFAULT 1,
			created_at INTEGER NOT NULL DEFAULT (strftime('%s', 'now')),
			updated_at INTEGER NOT NULL DEFAULT (strftime('%s', 'now')),
			UNIQUE (workspace_id, name)
		);
		CREATE INDEX IF NOT EXISTS idx_pantry_workspace ON pantry_items(workspace_id, expires_on);
	`)
	if err != nil {
		log.Fatal("Pantry migration failed:", err)
	}
}

// Status says why (or whether) the item should be bought, as of today.
func (p PantryItem) Status(today time.Time, soonDays int) string {
	if p.AvailableQuantity <= 0 {
		return PantryEmpty
	}
	days := p.DaysLeft(today)
	switch {
	case days < 0:
		return PantryExpired
	case days <= soonDays:
		return PantrySoon
	}
	return PantryOK
}

// DaysLeft is the number of days until the expiration date (negative once past it).
func (p PantryItem) DaysLeft(today time.Time) int {
	exp, err := time.ParseInLocation(PantryDateLayout, p.ExpiresOn, today.Location())
	if err != nil {
		return 0
	}
	y, m, d := today.Date()
	start := time.Date(y, m, d, 0, 0, 0, 0, today.Location())
	// Round: days across a DST change are 23 or 25 hours long.
	return int(math.Round(exp.Sub(start).Hours() / 24))
}

const pantryColumns = `id, workspace_id, holder, name, historic_quantity, available_quantity, expires_on, dismissed, purchases`

func scanPantry(row interface{ Scan(...any) error }) (*PantryItem, error) {
	var p PantryItem
	err := row.Scan(&p.ID, &p.WorkspaceID, &p.Holder, &p.Name, &p.HistoricQuantity, &p.AvailableQuantity, &p.ExpiresOn, &p.Dismissed, &p.Purchases)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrPantryNotFound
	}
	return &p, err
}

// AddPantryItem stores a purchase. If the workspace already has the product
// (same name, any case) it is restocked: both quantities grow, the expiration
// date becomes the new one and a dismissed suggestion comes back to life.
func AddPantryItem(workspaceID int64, holder, name string, quantity int, expiresOn string) (item *PantryItem, restocked bool, err error) {
	tx, err := DB.Begin()
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()

	var id string
	err = tx.QueryRow(`SELECT id FROM pantry_items WHERE workspace_id = ? AND name = ?`, workspaceID, name).Scan(&id)
	switch {
	case err == nil:
		restocked = true
		_, err = tx.Exec(`
			UPDATE pantry_items SET historic_quantity = historic_quantity + ?, available_quantity = available_quantity + ?,
				expires_on = ?, dismissed = FALSE, purchases = purchases + 1, updated_at = strftime('%s', 'now')
			WHERE id = ?`, quantity, quantity, expiresOn, id)
	case errors.Is(err, sql.ErrNoRows):
		id = uuid.NewString()
		_, err = tx.Exec(`
			INSERT INTO pantry_items (id, workspace_id, holder, name, historic_quantity, available_quantity, expires_on)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, id, workspaceID, holder, name, quantity, quantity, expiresOn)
	}
	if err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	item, err = GetPantryItem(id)
	return item, restocked, err
}

func GetPantryItem(id string) (*PantryItem, error) {
	return scanPantry(DB.QueryRow(`SELECT `+pantryColumns+` FROM pantry_items WHERE id = ?`, id))
}

// GetPantryItems lists a workspace's pantry, soonest expiration first.
func GetPantryItems(workspaceID int64) ([]PantryItem, error) {
	rows, err := DB.Query(`SELECT `+pantryColumns+` FROM pantry_items WHERE workspace_id = ? ORDER BY expires_on, name`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []PantryItem{}
	for rows.Next() {
		p, err := scanPantry(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, *p)
	}
	return items, rows.Err()
}

// UsePantryItem takes amount away from what is left, never below zero.
func UsePantryItem(id string, amount int) (*PantryItem, error) {
	if _, err := DB.Exec(`UPDATE pantry_items SET available_quantity = MAX(0, available_quantity - ?), updated_at = strftime('%s', 'now') WHERE id = ?`, amount, id); err != nil {
		return nil, err
	}
	return GetPantryItem(id)
}

// SetPantryDismissed hides (or shows again) an item on the shopping suggestions.
func SetPantryDismissed(id string, dismissed bool) error {
	_, err := DB.Exec(`UPDATE pantry_items SET dismissed = ?, updated_at = strftime('%s', 'now') WHERE id = ?`, dismissed, id)
	return err
}

func DeletePantryItem(id string) error {
	_, err := DB.Exec(`DELETE FROM pantry_items WHERE id = ?`, id)
	return err
}

// WorkspaceOfPantryItem returns the workspace that owns the item, or 0.
func WorkspaceOfPantryItem(id string) int64 {
	var ws int64
	if err := DB.QueryRow(`SELECT workspace_id FROM pantry_items WHERE id = ?`, id).Scan(&ws); err != nil {
		return 0
	}
	return ws
}

// PantryListTarget picks the section of a shopping list where a product goes:
// the section it was last added to (item history) if that is in this list,
// else the list's first section. sectionID is 0 when the list has no sections.
// existing is the product when the list already has it (any section, any case).
func PantryListTarget(workspaceID, listID int64, name string) (sectionID int64, existing *Item, err error) {
	var itemID int64
	err = DB.QueryRow(`
		SELECT i.id FROM items i JOIN sections s ON s.id = i.section_id
		WHERE s.list_id = ? AND i.name = ? COLLATE NOCASE
		ORDER BY i.completed, i.id LIMIT 1`, listID, name).Scan(&itemID)
	switch {
	case err == nil:
		existing, err = GetItemByID(itemID)
		if err != nil {
			return 0, nil, err
		}
		return existing.SectionID, existing, nil
	case !errors.Is(err, sql.ErrNoRows):
		return 0, nil, err
	}
	err = DB.QueryRow(`
		SELECT s.id FROM item_history h JOIN sections s ON s.id = h.last_section_id
		WHERE h.workspace_id = ? AND h.name = ? COLLATE NOCASE AND s.list_id = ?`, workspaceID, name, listID).Scan(&sectionID)
	if err == nil {
		return sectionID, nil, nil
	}
	err = DB.QueryRow(`SELECT id FROM sections WHERE list_id = ? ORDER BY sort_order, id LIMIT 1`, listID).Scan(&sectionID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil, nil
	}
	return sectionID, nil, err
}
