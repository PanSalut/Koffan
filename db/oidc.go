package db

import (
	"database/sql"
	"errors"
	"log"
)

var ErrOIDCLinkUnavailable = errors.New("OIDC identity cannot be linked")

func migrateOIDC() {
	_, err := DB.Exec(`
		CREATE TABLE IF NOT EXISTS oidc_identities (
			issuer TEXT NOT NULL,
			subject TEXT NOT NULL,
			user_id INTEGER NOT NULL UNIQUE REFERENCES users(id) ON DELETE CASCADE,
			PRIMARY KEY (issuer, subject)
		);
		CREATE TABLE IF NOT EXISTS oidc_flows (
			state TEXT PRIMARY KEY NOT NULL,
			browser TEXT NOT NULL,
			nonce TEXT NOT NULL,
			verifier TEXT NOT NULL,
			session_id TEXT NOT NULL,
			expires_at INTEGER NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_oidc_flows_expiry ON oidc_flows(expires_at);
	`)
	if err != nil {
		log.Fatal("OIDC migration failed: ", err)
	}
}

type OIDCFlow struct {
	State, Browser, Nonce, Verifier string
	SessionID                       string // Set only when linking an existing account.
	ExpiresAt                       int64
}

func StoreOIDCFlow(flow OIDCFlow, now int64) error {
	tx, err := DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM oidc_flows WHERE expires_at <= ?`, now); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO oidc_flows (state, browser, nonce, verifier, session_id, expires_at) VALUES (?, ?, ?, ?, ?, ?)`,
		flow.State, flow.Browser, flow.Nonce, flow.Verifier, flow.SessionID, flow.ExpiresAt); err != nil {
		return err
	}
	return tx.Commit()
}

func ConsumeOIDCFlow(state, browser string, now int64) (OIDCFlow, error) {
	var flow OIDCFlow
	err := DB.QueryRow(`DELETE FROM oidc_flows WHERE state = ? AND browser = ? AND expires_at > ?
		RETURNING nonce, verifier, session_id`, state, browser, now).
		Scan(&flow.Nonce, &flow.Verifier, &flow.SessionID)
	return flow, err
}

func OIDCAccountState(userID int64) (linked, hasPassword bool, err error) {
	err = DB.QueryRow(`SELECT EXISTS (SELECT 1 FROM oidc_identities WHERE user_id = users.id), password_hash <> ?
		FROM users WHERE id = ?`, noLocalPasswordHash, userID).Scan(&linked, &hasPassword)
	return
}

func LinkOIDCIdentity(sessionID, issuer, subject string, now int64) error {
	res, err := DB.Exec(`INSERT INTO oidc_identities (issuer, subject, user_id)
		SELECT ?, ?, u.id FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.id = ? AND s.expires_at > ?
		ON CONFLICT DO NOTHING`, issuer, subject, sessionID, now)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrOIDCLinkUnavailable
	}
	return nil
}

func UnlinkOIDCIdentity(userID int64) error {
	tx, err := DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`DELETE FROM oidc_identities WHERE user_id = ?`, userID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrOIDCLinkUnavailable
	}
	if _, err := tx.Exec(`DELETE FROM sessions WHERE user_id = ?`, userID); err != nil {
		return err
	}
	return tx.Commit()
}

type OIDCProfile struct {
	Username, DisplayName string
}

// CreateOIDCSession provisions only when given a profile. It stores the session
// in the same transaction so account deletion or unlinking cannot race its creation.
func CreateOIDCSession(issuer, subject string, profile *OIDCProfile, sessionID string, expiresAt int64) error {
	tx, err := DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var userID int64
	err = tx.QueryRow(`SELECT user_id FROM oidc_identities WHERE issuer = ? AND subject = ?`, issuer, subject).Scan(&userID)
	if profile != nil && errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRow(`INSERT INTO users (username, display_name, password_hash) VALUES (?, ?, ?)
			ON CONFLICT (username) DO NOTHING RETURNING id`, profile.Username, profile.DisplayName, noLocalPasswordHash).Scan(&userID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUserExists
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO oidc_identities (issuer, subject, user_id) VALUES (?, ?, ?)`, issuer, subject, userID)
	}
	if err != nil {
		return err
	}
	workspaceID, err := firstSessionWorkspace(tx, userID)
	if err != nil {
		return err
	}
	if err := createUserSession(tx, sessionID, expiresAt, userID, workspaceID); err != nil {
		return err
	}
	return tx.Commit()
}
