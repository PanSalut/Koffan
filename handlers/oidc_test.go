package handlers

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"shopping-list/db"

	"github.com/gofiber/fiber/v2"
)

const (
	testOIDCClient = "koffan-test"
	testOIDCSecret = "test-client-secret"
)

type testOIDCProvider struct {
	server *httptest.Server
	grants sync.Map
}

type testOIDCGrant struct {
	challenge string
	claims    map[string]any
}

func newTestOIDCProvider(t *testing.T) *testOIDCProvider {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding
	provider := &testOIDCProvider{}
	provider.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := "https://" + r.Host
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			json.NewEncoder(w).Encode(map[string]any{
				"issuer": base, "authorization_endpoint": base + "/authorize",
				"token_endpoint": base + "/token", "jwks_uri": base + "/jwks",
				"id_token_signing_alg_values_supported": []string{"RS256"},
			})
		case "/jwks":
			json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
				"kty": "RSA", "kid": "oidc-test", "alg": "RS256",
				"n": enc.EncodeToString(key.N.Bytes()), "e": "AQAB",
			}}})
		case "/token":
			client, secret, ok := r.BasicAuth()
			if r.Method != http.MethodPost || !ok || client != testOIDCClient || secret != testOIDCSecret || r.ParseForm() != nil {
				http.Error(w, "invalid client", http.StatusUnauthorized)
				return
			}
			entry, ok := provider.grants.LoadAndDelete(r.Form.Get("code"))
			if !ok {
				http.Error(w, "invalid code", http.StatusBadRequest)
				return
			}
			grant := entry.(testOIDCGrant)
			challenge := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			if grant.challenge != enc.EncodeToString(challenge[:]) {
				http.Error(w, "invalid verifier", http.StatusBadRequest)
				return
			}
			header := enc.EncodeToString([]byte(`{"alg":"RS256","kid":"oidc-test"}`))
			payload, err := json.Marshal(grant.claims)
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			data := header + "." + enc.EncodeToString(payload)
			digest := sha256.Sum256([]byte(data))
			signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			json.NewEncoder(w).Encode(map[string]string{
				"access_token": "fixture-only", "token_type": "Bearer", "id_token": data + "." + enc.EncodeToString(signature),
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(provider.server.Close)
	return provider
}

func newOIDCTestApp(t *testing.T, provider *testOIDCProvider, group string) *fiber.App {
	t.Helper()
	t.Setenv("MULTI_USER", "true")
	t.Setenv("DISABLE_AUTH", "false")
	t.Setenv("OIDC_ISSUER_URL", provider.server.URL)
	t.Setenv("OIDC_CLIENT_ID", testOIDCClient)
	t.Setenv("OIDC_CLIENT_SECRET", testOIDCSecret)
	t.Setenv("OIDC_REDIRECT_URL", "https://koffan.example"+oidcCallbackPath)
	t.Setenv("OIDC_ALLOWED_GROUP", group)
	s, err := NewOIDCLoginFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	s.client.Transport = provider.server.Client().Transport
	app := fiber.New()
	app.Get("/login", s.LoginPage)
	app.Post("/login", Login)
	app.Post("/logout", Logout)
	s.RegisterPublicRoutes(app)
	app.Use(AuthMiddleware)
	RegisterRoutes(app, s)
	return app
}

func oidcTestCookie(headers http.Header, name string) *http.Cookie {
	for _, cookie := range (&http.Response{Header: headers}).Cookies() {
		if cookie.Name == name && cookie.Value != "" {
			return cookie
		}
	}
	return nil
}

func beginOIDCTest(t *testing.T, app *fiber.App, sessionID, path string, form url.Values) (*http.Cookie, url.Values) {
	t.Helper()
	res := authDo(t, app, sessionID, http.MethodPost, path, form, map[string]string{"Sec-Fetch-Site": "same-origin"})
	destination, err := url.Parse(res.location)
	if err != nil || res.status != http.StatusSeeOther || destination.Path != "/authorize" {
		t.Fatalf("start: status=%d location=%q body=%q", res.status, res.location, res.body)
	}
	cookie := oidcTestCookie(res.header, oidcCookieName)
	if cookie == nil || !cookie.Secure || !cookie.HttpOnly || cookie.Path != "/" ||
		cookie.SameSite != http.SameSiteLaxMode || res.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("missing browser-bound cookie or cache protection: %v", res.header)
	}
	query := destination.Query()
	if query.Get("code_challenge_method") != "S256" || query.Get("state") == "" || query.Get("nonce") == "" {
		t.Fatalf("missing PKCE, state or nonce: %v", query)
	}
	return cookie, query
}

func (p *testOIDCProvider) grant(query url.Values, subject string, claims map[string]any) string {
	payload := map[string]any{
		"iss": p.server.URL, "aud": testOIDCClient, "sub": subject,
		"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(), "nonce": query.Get("nonce"),
	}
	for k, v := range claims {
		payload[k] = v
	}
	code := rand.Text()
	p.grants.Store(code, testOIDCGrant{challenge: query.Get("code_challenge"), claims: payload})
	return oidcCallbackPath + "?" + url.Values{"state": {query.Get("state")}, "code": {code}}.Encode()
}

func completeOIDCTest(t *testing.T, app *fiber.App, callback string, browser *http.Cookie, localSession string) authResult {
	t.Helper()
	cookies := browser.String()
	if localSession != "" {
		cookies += "; " + (&http.Cookie{Name: SessionCookieName, Value: localSession}).String()
	}
	return authDo(t, app, "", http.MethodGet, callback, nil, map[string]string{"Cookie": cookies})
}

func oidcTestSession(t *testing.T, result authResult) *db.Session {
	t.Helper()
	cookie := oidcTestCookie(result.header, SessionCookieName)
	if result.location != "/" || cookie == nil || !cookie.Secure {
		t.Fatalf("expected a local session, got status=%d location=%q", result.status, result.location)
	}
	session, err := db.GetSession(cookie.Value)
	if err != nil {
		t.Fatal(err)
	}
	return session
}

func TestOIDCProvisioningHasNoWorkspaceAndRechecksGroup(t *testing.T) {
	initTestDatabase(t)
	provider := newTestOIDCProvider(t)
	app := newOIDCTestApp(t, provider, "family")
	browser, query := beginOIDCTest(t, app, "", oidcStartPath, nil)
	if !strings.Contains(query.Get("scope"), "groups") {
		t.Fatalf("group scope was not requested: %q", query.Get("scope"))
	}
	claims := map[string]any{"preferred_username": "sam", "name": "Sam", "groups": []string{"family"}}
	callback := provider.grant(query, "family-member", claims)
	session := oidcTestSession(t, completeOIDCTest(t, app, callback, browser, ""))
	user, err := db.GetUserByUsername("sam")
	if err != nil || user.ID != session.UserID || user.IsAdmin || session.WorkspaceID != 0 {
		t.Fatalf("unexpected provisioned account: user=%+v session=%+v err=%v", user, session, err)
	}
	if locked := authDo(t, app, session.ID, http.MethodGet, "/", nil, nil); locked.location != "/workspaces" {
		t.Fatalf("unassigned user should be sent to workspace management: %+v", locked)
	}
	if _, err := db.Authenticate("sam", ""); !errors.Is(err, db.ErrInvalidCredentials) {
		t.Fatalf("provisioned user unexpectedly has a local password: %v", err)
	}
	if replay := completeOIDCTest(t, app, callback, browser, ""); replay.location != "/login?error=oidc_failed" || oidcTestCookie(replay.header, SessionCookieName) != nil {
		t.Fatalf("consumed login was accepted: %+v", replay)
	}
	browser, query = beginOIDCTest(t, app, "", oidcStartPath, nil)
	callback = provider.grant(query, "family-member", claims)
	if again := oidcTestSession(t, completeOIDCTest(t, app, callback, browser, "")); again.UserID != user.ID || again.ID == session.ID {
		t.Fatalf("repeat login should reuse the account but not the session: %+v", again)
	}
	delete(claims, "groups")
	browser, query = beginOIDCTest(t, app, "", oidcStartPath, nil)
	denied := completeOIDCTest(t, app, provider.grant(query, "family-member", claims), browser, "")
	if denied.location != "/login?error=oidc_failed" || oidcTestCookie(denied.header, SessionCookieName) != nil {
		t.Fatalf("login was allowed after group removal: %+v", denied)
	}
	if _, err := db.GetSession(session.ID); err != nil {
		t.Fatalf("group removal should not revoke the existing session: %v", err)
	}
}

func TestOIDCExplicitLinkAndUnlinkPreserveLocalAccount(t *testing.T) {
	initTestDatabase(t)
	provider := newTestOIDCProvider(t)
	app := newOIDCTestApp(t, provider, "")
	household := newGuardHousehold(t, "alex")
	localSession := sessionFor(t, household.user, household.workspace.ID)
	password := url.Values{"current_password": {"correct horse battery"}}
	claims := map[string]any{"preferred_username": "alex"}
	browser, query := beginOIDCTest(t, app, "", oidcStartPath, nil)
	unknown := completeOIDCTest(t, app, provider.grant(query, "external", claims), browser, "")
	if unknown.location != "/login?error=oidc_link_required" {
		t.Fatalf("existing username must not link automatically: %+v", unknown)
	}

	bad := authDo(t, app, localSession, http.MethodPost, oidcLinkPath, url.Values{"current_password": {"wrong"}}, nil)
	if bad.location != "/workspaces?error=wrong_password" {
		t.Fatalf("link did not require the local password: %+v", bad)
	}
	browser, query = beginOIDCTest(t, app, localSession, oidcLinkPath, password)
	switched := completeOIDCTest(t, app, provider.grant(query, "external", claims), browser, sessionFor(t, household.user, 0))
	if switched.location != "/workspaces?error=oidc_failed" {
		t.Fatalf("link accepted a different session: %+v", switched)
	}
	browser, query = beginOIDCTest(t, app, localSession, oidcLinkPath, password)
	linked := completeOIDCTest(t, app, provider.grant(query, "external", claims), browser, localSession)
	if linked.location != "/workspaces?notice=oidc_linked" {
		t.Fatalf("link failed: %+v", linked)
	}
	browser, query = beginOIDCTest(t, app, "", oidcStartPath, nil)
	claims["preferred_username"] = "changed-at-provider"
	session := oidcTestSession(t, completeOIDCTest(t, app, provider.grant(query, "external", claims), browser, ""))
	if session.UserID != household.user.ID || session.WorkspaceID != household.workspace.ID {
		t.Fatalf("linked account did not keep its original workspace: %+v", session)
	}
	provider.server.Close()
	unlinked := authDo(t, app, localSession, http.MethodPost, "/account/oidc/unlink", password, nil)
	if unlinked.location != "/login" {
		t.Fatalf("unlink must work even when the provider is down: %+v", unlinked)
	}
	for _, id := range []string{session.ID, localSession} {
		if _, err := db.GetSession(id); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("unlink did not revoke a session: %v", err)
		}
	}
	local := authDo(t, app, "", http.MethodPost, "/login", url.Values{"username": {household.user.Username}, "password": {"correct horse battery"}}, nil)
	if local.location != "/" || oidcTestCookie(local.header, SessionCookieName) == nil {
		t.Fatalf("the local password stopped working: %+v", local)
	}
}

func TestOIDCCallbackRejectsInvalidTransactionsWithoutCreatingAccounts(t *testing.T) {
	initTestDatabase(t)
	provider := newTestOIDCProvider(t)
	app := newOIDCTestApp(t, provider, "family")
	for _, tc := range []struct {
		name     string
		modify   map[string]any
		mismatch bool
		expired  bool
	}{
		{name: "wrong group", modify: map[string]any{"groups": []string{"Family"}}},
		{name: "malformed groups", modify: map[string]any{"groups": []any{"family", nil}}},
		{name: "wrong audience", modify: map[string]any{"aud": "other-app"}},
		{name: "wrong nonce", modify: map[string]any{"nonce": "different"}},
		{name: "different browser", mismatch: true},
		{name: "expired transaction", expired: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			browser, query := beginOIDCTest(t, app, "", oidcStartPath, nil)
			claims := map[string]any{"preferred_username": "never-created", "groups": []string{"family"}}
			for k, v := range tc.modify {
				claims[k] = v
			}
			if tc.mismatch {
				browser.Value = rand.Text()
			}
			if tc.expired {
				if _, err := db.DB.Exec("UPDATE oidc_flows SET expires_at = 0 WHERE state = ?", query.Get("state")); err != nil {
					t.Fatal(err)
				}
			}
			result := completeOIDCTest(t, app, provider.grant(query, tc.name, claims), browser, "")
			if result.location != "/login?error=oidc_failed" || oidcTestCookie(result.header, SessionCookieName) != nil ||
				result.header.Get("Cache-Control") != "no-store" || result.header.Get("Referrer-Policy") != "no-referrer" {
				t.Fatalf("invalid callback: %+v", result)
			}
			if n := db.CountUsers(); n != 0 {
				t.Fatalf("invalid callback provisioned %d accounts", n)
			}
		})
	}
}

func TestOIDCDiscoveryFailureDoesNotBlockPasswordLogin(t *testing.T) {
	initTestDatabase(t)
	provider := newTestOIDCProvider(t)
	app := newOIDCTestApp(t, provider, "")
	user := newGuardHousehold(t, "local").user
	provider.server.Close()
	oidc := authDo(t, app, "", http.MethodPost, oidcStartPath, nil, nil)
	if oidc.location != "/login?error=oidc_failed" {
		t.Fatalf("discovery error was not surfaced: %+v", oidc)
	}
	res := authDo(t, app, "", http.MethodPost, "/login",
		url.Values{"username": {user.Username}, "password": {"correct horse battery"}}, nil)
	cookie := oidcTestCookie(res.header, SessionCookieName)
	if res.location != "/" || cookie == nil {
		t.Fatalf("fallback login did not create a session: %+v", res)
	}
	if session, err := db.GetSession(cookie.Value); err != nil || session.UserID != user.ID {
		t.Fatalf("incorrect fallback session: %+v, %v", session, err)
	}
}
