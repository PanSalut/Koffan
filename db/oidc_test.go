package db

import (
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestOIDCProvisioningReusesOneAccountAndDeletionRemovesTheLink(t *testing.T) {
	initOfflineDatabase(t)
	local := newHousehold(t, "existing")
	// Simulate adding the OIDC schema to a database with local accounts.
	if _, err := DB.Exec(`DROP TABLE oidc_identities; DROP TABLE oidc_flows`); err != nil {
		t.Fatal(err)
	}
	migrateOIDC()
	migrateOIDC()
	if user, err := Authenticate(local.user.Username, "correct horse battery"); err != nil || user.ID != local.user.ID {
		t.Fatalf("OIDC migration changed local credentials: user=%+v err=%v", user, err)
	}
	issuer, subject := "https://issuer.example", "account"
	expiry := time.Now().Add(time.Hour).Unix()
	if err := CreateOIDCSession(issuer, subject, &OIDCProfile{Username: local.user.Username}, "collision", expiry); !errors.Is(err, ErrUserExists) {
		t.Fatalf("OIDC provisioning should not claim a matching local username: %v", err)
	}

	profile := &OIDCProfile{Username: "oidc-new", DisplayName: "OIDC User"}
	ids := []string{"oidc-session-1", "oidc-session-2"}
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Go(func() {
			if err := CreateOIDCSession(issuer, subject, profile, id, expiry); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	user, err := GetUserByUsername(profile.Username)
	if err != nil || user.ID == local.user.ID {
		t.Fatalf("new identity did not get its own account: user=%+v err=%v", user, err)
	}
	for _, id := range ids {
		if session, err := GetSession(id); err != nil || session.UserID != user.ID {
			t.Fatalf("concurrent login did not use the same local account: session=%+v err=%v", session, err)
		}
	}
	if err := DeleteUser(user.ID); err != nil {
		t.Fatal(err)
	}
	if err := CreateOIDCSession(issuer, subject, nil, "after-delete", expiry); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("deleted account's external link retained access: %v", err)
	}
	for _, id := range ids {
		if _, err := GetSession(id); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("deleted account still has a session: %v", err)
		}
	}
}
