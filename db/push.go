package db

import (
	"database/sql"
	"errors"
	"log"
)

// PushSubscription is one browser that asked for pantry notifications. It
// belongs to the workspace that was open when it subscribed. Lang is the
// language that browser chose ("" follows the server's DEFAULT_LANG).
type PushSubscription struct {
	Endpoint    string
	WorkspaceID int64
	UserID      int64
	P256dh      string
	Auth        string
	Lang        string
}

func migratePush() {
	_, err := DB.Exec(`
		CREATE TABLE IF NOT EXISTS push_subscriptions (
			endpoint TEXT PRIMARY KEY,
			workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
			user_id INTEGER NOT NULL DEFAULT 0,
			p256dh TEXT NOT NULL,
			auth TEXT NOT NULL,
			lang TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL DEFAULT (strftime('%s', 'now'))
		);
		CREATE INDEX IF NOT EXISTS idx_push_workspace ON push_subscriptions(workspace_id);
		CREATE TABLE IF NOT EXISTS app_settings (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL
		);
	`)
	if err != nil {
		log.Fatal("Push migration failed:", err)
	}
}

// SavePushSubscription stores a browser's subscription. The same browser
// subscribing again (same endpoint) moves to the current workspace and keys.
func SavePushSubscription(s PushSubscription) error {
	_, err := DB.Exec(`
		INSERT INTO push_subscriptions (endpoint, workspace_id, user_id, p256dh, auth, lang) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(endpoint) DO UPDATE SET workspace_id = excluded.workspace_id, user_id = excluded.user_id,
			p256dh = excluded.p256dh, auth = excluded.auth, lang = excluded.lang`,
		s.Endpoint, s.WorkspaceID, s.UserID, s.P256dh, s.Auth, s.Lang)
	return err
}

// DeletePushSubscription removes a subscription; workspaceID 0 means any
// workspace (the push service said the subscription is gone).
func DeletePushSubscription(endpoint string, workspaceID int64) error {
	_, err := DB.Exec(`DELETE FROM push_subscriptions WHERE endpoint = ? AND (? = 0 OR workspace_id = ?)`, endpoint, workspaceID, workspaceID)
	return err
}

func PushSubscriptions(workspaceID int64) ([]PushSubscription, error) {
	rows, err := DB.Query(`SELECT endpoint, workspace_id, user_id, p256dh, auth, lang FROM push_subscriptions WHERE workspace_id = ?`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var subs []PushSubscription
	for rows.Next() {
		var s PushSubscription
		if err := rows.Scan(&s.Endpoint, &s.WorkspaceID, &s.UserID, &s.P256dh, &s.Auth, &s.Lang); err != nil {
			return nil, err
		}
		subs = append(subs, s)
	}
	return subs, rows.Err()
}

// HasPushSubscription reports whether this endpoint is subscribed in the workspace.
func HasPushSubscription(endpoint string, workspaceID int64) bool {
	var n int
	DB.QueryRow(`SELECT COUNT(*) FROM push_subscriptions WHERE endpoint = ? AND workspace_id = ?`, endpoint, workspaceID).Scan(&n)
	return n > 0
}

// SetPushLang updates the language of a subscribed browser, which follows the
// language its user picks in the settings.
func SetPushLang(endpoint string, workspaceID int64, lang string) error {
	_, err := DB.Exec(`UPDATE push_subscriptions SET lang = ? WHERE endpoint = ? AND workspace_id = ?`, lang, endpoint, workspaceID)
	return err
}

// GetSetting returns a stored setting, or "" when it was never set.
func GetSetting(key string) (string, error) {
	var value string
	err := DB.QueryRow(`SELECT value FROM app_settings WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

func SetSetting(key, value string) error {
	_, err := DB.Exec(`INSERT INTO app_settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// PantryItemsToWatch returns, per workspace, the products that are still at
// home (some left, suggestion not removed) and expire on or before lastDay.
// Only workspaces with at least one push subscription are included, and only
// workspaceID when it is not 0.
func PantryItemsToWatch(lastDay string, workspaceID int64) (map[int64][]PantryItem, error) {
	rows, err := DB.Query(`
		SELECT `+pantryColumns+` FROM pantry_items p
		WHERE available_quantity > 0 AND dismissed = FALSE AND expires_on <= ?
			AND (? = 0 OR workspace_id = ?)
			AND EXISTS (SELECT 1 FROM push_subscriptions s WHERE s.workspace_id = p.workspace_id)
		ORDER BY workspace_id, expires_on, name`, lastDay, workspaceID, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[int64][]PantryItem{}
	for rows.Next() {
		p, err := scanPantry(rows)
		if err != nil {
			return nil, err
		}
		result[p.WorkspaceID] = append(result[p.WorkspaceID], *p)
	}
	return result, rows.Err()
}
