package handlers

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"shopping-list/db"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/limiter"
	"golang.org/x/oauth2"
)

const (
	oidcStartPath    = "/auth/oidc/start"
	oidcCallbackPath = "/auth/oidc/callback"
	oidcLinkPath     = "/account/oidc/link"
	oidcCookieName   = "__Host-koffan-oidc"
	oidcFlowLifetime = 5 * time.Minute
	oidcTimeout      = 8 * time.Second
)

type OIDCLogin struct {
	issuer, group string
	config        oauth2.Config
	client        *http.Client
	provider      atomic.Pointer[oidc.Provider]
	startLimit    fiber.Handler
}

func NewOIDCLoginFromEnv() (*OIDCLogin, error) {
	issuer := os.Getenv("OIDC_ISSUER_URL")
	clientID := os.Getenv("OIDC_CLIENT_ID")
	secret := os.Getenv("OIDC_CLIENT_SECRET")
	callback := os.Getenv("OIDC_REDIRECT_URL")
	group := os.Getenv("OIDC_ALLOWED_GROUP")
	if issuer == "" && clientID == "" && secret == "" && callback == "" && group == "" {
		return nil, nil
	}
	if !MultiUser() {
		return nil, errors.New("OIDC requires MULTI_USER=true and active Koffan authentication")
	}
	if strings.TrimSpace(clientID) == "" || strings.TrimSpace(secret) == "" {
		return nil, errors.New("OIDC_CLIENT_ID and OIDC_CLIENT_SECRET are required")
	}
	if !validOIDCURL(issuer, "", false) {
		return nil, errors.New("OIDC_ISSUER_URL must be an HTTPS issuer URL without a query or fragment")
	}
	if !validOIDCURL(callback, oidcCallbackPath, false) {
		return nil, errors.New("OIDC_REDIRECT_URL must be an HTTPS URL ending in " + oidcCallbackPath + " without a query or fragment")
	}
	scopes := []string{oidc.ScopeOpenID, "profile"}
	if group != "" {
		scopes = append(scopes, "groups")
	}
	return &OIDCLogin{
		issuer: issuer,
		group:  group,
		config: oauth2.Config{ClientID: clientID, ClientSecret: secret, RedirectURL: callback, Scopes: scopes},
		client: &http.Client{
			Timeout:       oidcTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		startLimit: limiter.New(limiter.Config{
			Max:        20,
			Expiration: oidcFlowLifetime,
			LimitReached: func(c *fiber.Ctx) error {
				oidcResponseHeaders(c)
				if c.Path() == oidcLinkPath {
					return workspaceRedirect(c, "rate_limited")
				}
				return oidcLoginRedirect(c, "rate_limited")
			},
		}),
	}, nil
}

func validOIDCURL(raw, path string, allowQuery bool) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && !strings.Contains(raw, "#") &&
		(allowQuery || u.RawQuery == "" && !u.ForceQuery) && (path == "" || u.EscapedPath() == path)
}

func (s *OIDCLogin) enabled() bool {
	return s != nil && MultiUser()
}

func (s *OIDCLogin) RegisterPublicRoutes(app *fiber.App) {
	if s.enabled() {
		app.Post(oidcStartPath, s.startLimit, s.beginLogin)
		app.Get(oidcCallbackPath, s.callback)
	}
}

func (s *OIDCLogin) configuration(ctx context.Context) (*oidc.Provider, oauth2.Config, error) {
	config := s.config
	provider := s.provider.Load()
	if provider == nil {
		var err error
		provider, err = oidc.NewProvider(ctx, s.issuer)
		if err != nil {
			return nil, config, errors.New("provider discovery failed")
		}
		var metadata struct {
			JWKSURL string `json:"jwks_uri"`
		}
		endpoint := provider.Endpoint()
		if err := provider.Claims(&metadata); err != nil ||
			!validOIDCURL(endpoint.AuthURL, "", true) || !validOIDCURL(endpoint.TokenURL, "", true) ||
			!validOIDCURL(metadata.JWKSURL, "", true) {
			return nil, config, errors.New("provider metadata must advertise HTTPS authorization, token and JWKS URLs")
		}
		s.provider.CompareAndSwap(nil, provider)
		provider = s.provider.Load()
	}
	config.Endpoint = provider.Endpoint()
	return provider, config, nil
}

func oidcResponseHeaders(c *fiber.Ctx) {
	c.Set(fiber.HeaderCacheControl, "no-store")
	c.Set("Referrer-Policy", "no-referrer")
}

func oidcBrowserCookie(c *fiber.Ctx, value string, expiry time.Time) {
	c.Cookie(&fiber.Cookie{
		Name: oidcCookieName, Value: value, Expires: expiry, Path: "/",
		Secure: true, HTTPOnly: true, SameSite: "Lax",
	})
}

func oidcLoginRedirect(c *fiber.Ctx, code string) error {
	return c.Redirect("/login?error="+url.QueryEscape(code), fiber.StatusSeeOther)
}

func oidcFailure(c *fiber.Ctx, linking bool, reason string) error {
	log.Printf("[OIDC] %s", reason)
	if linking {
		return workspaceRedirect(c, "oidc_failed")
	}
	return oidcLoginRedirect(c, "oidc_failed")
}

func (s *OIDCLogin) beginLogin(c *fiber.Ctx) error {
	oidcResponseHeaders(c)
	if crossOriginRequest(c) {
		return sendError(c, fiber.StatusForbidden, "error.forbidden")
	}
	return s.begin(c, "")
}

func (s *OIDCLogin) link(c *fiber.Ctx) error {
	oidcResponseHeaders(c)
	if code := confirmCurrentPassword(c, CurrentUser(c).ID); code != "" {
		return workspaceRedirect(c, code)
	}
	return s.begin(c, c.Cookies(SessionCookieName))
}

func (s *OIDCLogin) begin(c *fiber.Ctx, sessionID string) error {
	ctx, cancel := context.WithTimeout(oidc.ClientContext(c.UserContext(), s.client), oidcTimeout)
	defer cancel()
	linking := sessionID != ""
	_, config, err := s.configuration(ctx)
	if err != nil {
		return oidcFailure(c, linking, err.Error())
	}
	now := time.Now()
	expiry := now.Add(oidcFlowLifetime)
	flow := db.OIDCFlow{
		State: rand.Text(), Browser: rand.Text(), Nonce: rand.Text(), Verifier: oauth2.GenerateVerifier(),
		SessionID: sessionID, ExpiresAt: expiry.Unix(),
	}
	if err := db.StoreOIDCFlow(flow, now.Unix()); err != nil {
		return oidcFailure(c, linking, "could not store login transaction")
	}
	oidcBrowserCookie(c, flow.Browser, expiry)
	options := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(flow.Verifier), oidc.Nonce(flow.Nonce)}
	if linking {
		options = append(options, oauth2.SetAuthURLParam("prompt", "login"))
	}
	return c.Redirect(config.AuthCodeURL(flow.State, options...), fiber.StatusSeeOther)
}

type oidcClaims struct {
	AuthorizedParty json.RawMessage `json:"azp"`
	Groups          []*string       `json:"groups"`
	Username        string          `json:"preferred_username"`
	Name            string          `json:"name"`
}

func (s *OIDCLogin) callback(c *fiber.Ctx) error {
	oidcResponseHeaders(c)
	state, browser := c.Query("state"), c.Cookies(oidcCookieName)
	if state == "" || browser == "" {
		return oidcFailure(c, false, "callback has no browser-bound state")
	}
	flow, err := db.ConsumeOIDCFlow(state, browser, time.Now().Unix())
	if errors.Is(err, sql.ErrNoRows) {
		return oidcFailure(c, false, "callback has no matching login transaction")
	}
	if err != nil {
		return oidcFailure(c, false, "could not consume login transaction")
	}
	oidcBrowserCookie(c, "", time.Now().Add(-time.Hour))
	linking := flow.SessionID != ""
	if linking && c.Cookies(SessionCookieName) != flow.SessionID {
		return oidcFailure(c, true, "local session changed during account linking")
	}
	iss := c.Query("iss")
	code := c.Query("code")
	if c.Query("error") != "" || code == "" || iss != "" && iss != s.issuer {
		return oidcFailure(c, linking, "provider did not return an authorization code for the configured issuer")
	}

	ctx, cancel := context.WithTimeout(oidc.ClientContext(c.UserContext(), s.client), oidcTimeout)
	defer cancel()
	provider, config, err := s.configuration(ctx)
	if err != nil {
		return oidcFailure(c, linking, err.Error())
	}
	tokens, err := config.Exchange(ctx, code, oauth2.VerifierOption(flow.Verifier))
	if err != nil {
		return oidcFailure(c, linking, "token exchange failed")
	}
	rawToken, ok := tokens.Extra("id_token").(string)
	if !ok || rawToken == "" {
		return oidcFailure(c, linking, "provider response contained no ID token")
	}
	token, err := provider.Verifier(&oidc.Config{ClientID: config.ClientID}).Verify(ctx, rawToken)
	if err != nil || token.Subject == "" || len(token.Subject) > 255 || token.Nonce != flow.Nonce {
		return oidcFailure(c, linking, "ID token validation failed")
	}
	var claims oidcClaims
	if err := token.Claims(&claims); err != nil {
		return oidcFailure(c, linking, "could not read ID token claims")
	}
	if len(token.Audience) > 1 || len(claims.AuthorizedParty) != 0 {
		var party string
		if err := json.Unmarshal(claims.AuthorizedParty, &party); err != nil || party != config.ClientID {
			return oidcFailure(c, linking, "ID token authorized party does not match the client")
		}
	}
	var profile *db.OIDCProfile
	if s.group != "" {
		if slices.Contains(claims.Groups, nil) ||
			!slices.ContainsFunc(claims.Groups, func(group *string) bool { return *group == s.group }) {
			return oidcFailure(c, linking, "configured group is missing from the ID token")
		}
		if !linking {
			profile = claims.profile()
		}
	}
	if linking {
		if err := db.LinkOIDCIdentity(flow.SessionID, token.Issuer, token.Subject, time.Now().Unix()); err != nil {
			return oidcFailure(c, true, "account link is unavailable")
		}
		return workspaceNotice(c, "oidc_linked")
	}

	sessionID := generateSessionID()
	expiresAt := time.Now().Add(getSessionDuration())
	err = db.CreateOIDCSession(token.Issuer, token.Subject, profile, sessionID, expiresAt.Unix())
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, db.ErrUserExists) {
		log.Print("[OIDC] No linked account available")
		return oidcLoginRedirect(c, "oidc_link_required")
	}
	if err != nil {
		return oidcFailure(c, false, "could not create local session")
	}
	return finishLogin(c, sessionID, expiresAt, true)
}

func (claims oidcClaims) profile() *db.OIDCProfile {
	username := strings.TrimSpace(claims.Username)
	if len(username) > MaxUsernameLength || !ValidUsername(username) {
		username = "oidc-" + strings.ToLower(rand.Text())
	}
	name := cleanDisplayName(claims.Name)
	if name == "" || len(name) > MaxDisplayNameLength {
		name = username
	}
	return &db.OIDCProfile{Username: username, DisplayName: name}
}

func unlinkOIDC(c *fiber.Ctx) error {
	oidcResponseHeaders(c)
	userID := CurrentUser(c).ID
	if code := confirmCurrentPassword(c, userID); code != "" {
		return workspaceRedirect(c, code)
	}
	if err := db.UnlinkOIDCIdentity(userID); err != nil {
		return oidcFailure(c, true, "could not unlink account")
	}
	closeWebSockets(func(client *webSocketClient) bool { return client.userID == userID })
	clearSessionCookie(c)
	return c.Redirect("/login", fiber.StatusSeeOther)
}
