package handlers

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"shopping-list/db"
	"shopping-list/i18n"

	"github.com/gofiber/fiber/v2"
	"golang.org/x/crypto/hkdf"
)

// fakeBrowser is a push subscription with real keys, so the test can decrypt
// what the server sends exactly like a browser would (RFC 8291, aes128gcm).
type fakeBrowser struct {
	endpoint string
	key      *ecdh.PrivateKey
	auth     []byte
}

func newFakeBrowser(t *testing.T, endpoint string) fakeBrowser {
	t.Helper()
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	rand.Read(auth)
	return fakeBrowser{endpoint, key, auth}
}

func (b fakeBrowser) subscription() map[string]any {
	enc := base64.RawURLEncoding.EncodeToString
	return map[string]any{"endpoint": b.endpoint, "keys": map[string]string{"p256dh": enc(b.key.PublicKey().Bytes()), "auth": enc(b.auth)}}
}

func (b fakeBrowser) decrypt(t *testing.T, body []byte) pushMessage {
	t.Helper()
	salt, idLen := body[:16], int(body[20])
	serverKey, err := ecdh.P256().NewPublicKey(body[21 : 21+idLen])
	if err != nil {
		t.Fatal(err)
	}
	secret, err := b.key.ECDH(serverKey)
	if err != nil {
		t.Fatal(err)
	}
	expand := func(secret, salt, info []byte, n int) []byte {
		out := make([]byte, n)
		io.ReadFull(hkdf.New(sha256.New, secret, salt, info), out)
		return out
	}
	info := append(append([]byte("WebPush: info\x00"), b.key.PublicKey().Bytes()...), serverKey.Bytes()...)
	ikm := expand(secret, b.auth, info, 32)
	block, _ := aes.NewCipher(expand(ikm, salt, []byte("Content-Encoding: aes128gcm\x00"), 16))
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, expand(ikm, salt, []byte("Content-Encoding: nonce\x00"), 12), body[21+idLen:], nil)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	plain = plain[:bytes.LastIndexByte(plain, 2)] // padding delimiter
	var message pushMessage
	if err := json.Unmarshal(plain, &message); err != nil {
		t.Fatalf("payload %q: %v", plain, err)
	}
	return message
}

// fakePushService records what the server sends and answers with a status per endpoint.
type fakePushService struct {
	mu       sync.Mutex
	requests []*http.Request
	bodies   [][]byte
	status   map[string]int
}

func (f *fakePushService) Do(req *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(req.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, req)
	f.bodies = append(f.bodies, body)
	status := f.status[req.URL.String()]
	if status == 0 {
		status = http.StatusCreated
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(""))}, nil
}

func useFakePushService(t *testing.T) *fakePushService {
	fake := &fakePushService{status: map[string]int{}}
	previous := pushHTTPClient
	pushHTTPClient = fake
	t.Cleanup(func() { pushHTTPClient = previous })
	return fake
}

func postJSON(t *testing.T, app *fiber.App, session, path string, body any) (int, map[string]any) {
	t.Helper()
	data, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", path, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: session})
	resp, err := app.Test(req, 30_000)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestValidPushEndpoint(t *testing.T) {
	for endpoint, want := range map[string]bool{
		"https://fcm.googleapis.com/fcm/send/abc":                      true,
		"https://updates.push.services.mozilla.com/wpush/v2/abc":       true,
		"https://web.push.apple.com/QGt":                               true,
		"https://db5p.notify.windows.com/w/?token=x":                   true,
		"http://fcm.googleapis.com/fcm/send/abc":                       false, // not https
		"https://127.0.0.1/admin":                                      false,
		"https://localhost:8080/api":                                   false,
		"https://evilfcm.googleapis.com.attacker.net/x":                false,
		"https://user:pass@fcm.googleapis.com/x":                       false,
		"https://fcm.googleapis.com.evil.com/x":                        false,
		"https://" + strings.Repeat("a", 2100) + ".fcm.googleapis.com": false,
		"not a url": false,
	} {
		if got := validPushEndpoint(endpoint); got != want {
			t.Errorf("validPushEndpoint(%.60q) = %v, want %v", endpoint, got, want)
		}
	}
}

func TestPushSubscribeTestAndDailyCheck(t *testing.T) {
	t.Setenv("MULTI_USER", "true")
	initTestDatabase(t)
	if err := i18n.Init(); err != nil {
		t.Fatal(err)
	}
	fixPantryClock(t, "2026-12-14")
	fake := useFakePushService(t)
	a := newGuardHousehold(t, "alpha")
	b := newGuardHousehold(t, "beta")
	app := authApp()
	sessionA := sessionFor(t, a.user, a.workspace.ID)
	sessionB := sessionFor(t, b.user, b.workspace.ID)

	// The public key is created once and stays the same.
	key1 := authDo(t, app, sessionA, "GET", "/pantry/push/key", nil, nil)
	key2 := authDo(t, app, sessionB, "GET", "/pantry/push/key", nil, nil)
	if key1.status != 200 || key1.body != key2.body || !strings.Contains(key1.body, `"subscribed":false`) {
		t.Fatalf("key: %d %s / %s", key1.status, key1.body, key2.body)
	}

	phone := newFakeBrowser(t, "https://fcm.googleapis.com/fcm/send/phone")
	laptop := newFakeBrowser(t, "https://updates.push.services.mozilla.com/wpush/v2/laptop")
	if status, _ := postJSON(t, app, sessionA, "/pantry/push/subscribe", map[string]any{"endpoint": "https://127.0.0.1/x", "keys": map[string]string{"p256dh": "a", "auth": "b"}}); status != 400 {
		t.Fatalf("internal endpoint accepted: %d", status)
	}
	for _, browser := range []fakeBrowser{phone, laptop} {
		if status, out := postJSON(t, app, sessionA, "/pantry/push/subscribe", browser.subscription()); status != 200 || out["subscribed"] != true {
			t.Fatalf("subscribe: %d %v", status, out)
		}
	}
	if r := authDo(t, app, sessionA, "GET", "/pantry/push/key?endpoint="+url.QueryEscape(phone.endpoint), nil, nil); !strings.Contains(r.body, `"subscribed":true`) {
		t.Fatalf("phone should be subscribed: %s", r.body)
	}
	// Beta cannot unsubscribe alpha's phone.
	postJSON(t, app, sessionB, "/pantry/push/unsubscribe", map[string]string{"endpoint": phone.endpoint})
	if !db.HasPushSubscription(phone.endpoint, a.workspace.ID) {
		t.Fatal("another workspace removed the subscription")
	}

	// Test button with nothing expiring: a "notifications work" message.
	if status, out := postJSON(t, app, sessionA, "/pantry/push/test", nil); status != 200 || out["sent"] != float64(2) {
		t.Fatalf("test push: %d %v", status, out)
	}
	if msg := phone.decrypt(t, fake.bodies[0]); msg.Title != "Notifications work" || msg.URL != "/pantry" {
		t.Fatalf("test message = %+v", msg)
	}
	req := fake.requests[0]
	if !strings.HasPrefix(req.Header.Get("Authorization"), "vapid t=") || req.Header.Get("Content-Encoding") != "aes128gcm" || req.Header.Get("TTL") == "" {
		t.Fatalf("push request headers = %v", req.Header)
	}

	// Pantry: one expired, one expiring tomorrow, one fine, one used up, one dismissed.
	ws := a.workspace.ID
	for _, p := range []struct {
		name    string
		expires string
	}{{"Yogurt", "2026-12-12"}, {"Milk", "2026-12-15"}, {"Rice", "2027-05-01"}, {"Bread", "2026-12-14"}, {"Ham", "2026-12-13"}} {
		if _, _, err := db.AddPantryItem(ws, "alpha", p.name, 1, p.expires); err != nil {
			t.Fatal(err)
		}
	}
	items, _ := db.GetPantryItems(ws)
	for _, item := range items {
		switch item.Name {
		case "Bread":
			db.UsePantryItem(item.ID, 1)
		case "Ham":
			db.SetPantryDismissed(item.ID, true)
		}
	}
	// Beta has expiring food but no subscribed device: nothing is sent there.
	db.AddPantryItem(b.workspace.ID, "beta", "Fish", 1, "2026-12-13")

	day := func(s string, hour int) time.Time {
		d, _ := time.ParseInLocation(db.PantryDateLayout, s, time.Local)
		return d.Add(time.Duration(hour) * time.Hour)
	}
	fake.bodies, fake.requests = nil, nil
	if RunDailyPantryCheck(day("2026-12-14", 8)) {
		t.Fatal("ran before the check hour")
	}
	if !RunDailyPantryCheck(day("2026-12-14", 9)) || len(fake.bodies) != 2 {
		t.Fatalf("daily check at 9: %d notifications", len(fake.bodies))
	}
	msg := laptop.decrypt(t, fake.bodies[1])
	if msg.Title != "2 products have expired or expire soon" || msg.Body != "Expired: Yogurt\nExpire soon: Milk" || msg.URL != "/pantry/shopping" {
		t.Fatalf("daily message = %+v", msg)
	}
	if RunDailyPantryCheck(day("2026-12-14", 15)) || len(fake.bodies) != 2 {
		t.Fatal("the daily check ran twice on the same day")
	}

	// Next day the phone's subscription is gone (410): it is removed.
	fake.status[phone.endpoint] = http.StatusGone
	if !RunDailyPantryCheck(day("2026-12-15", 10)) {
		t.Fatal("did not run the next day")
	}
	if db.HasPushSubscription(phone.endpoint, ws) || !db.HasPushSubscription(laptop.endpoint, ws) {
		t.Fatal("expired subscription should be removed, the other kept")
	}

	// Leaving the workspace stops its notifications on that person's devices.
	other, _ := db.CreateUser("gamma", "gamma", "correct horse battery", false)
	db.AddMember(ws, other.ID, db.RoleMember)
	sessionC := sessionFor(t, other, ws)
	tablet := newFakeBrowser(t, "https://fcm.googleapis.com/fcm/send/tablet")
	postJSON(t, app, sessionC, "/pantry/push/subscribe", tablet.subscription())
	if err := db.RemoveMember(ws, other.ID); err != nil {
		t.Fatal(err)
	}
	if db.HasPushSubscription(tablet.endpoint, ws) {
		t.Fatal("removed member still subscribed")
	}

	if status, _ := postJSON(t, app, sessionA, "/pantry/push/unsubscribe", map[string]string{"endpoint": laptop.endpoint}); status != 200 || db.HasPushSubscription(laptop.endpoint, ws) {
		t.Fatal("unsubscribe failed")
	}
}

func TestPantryMessageInRomanian(t *testing.T) {
	if err := i18n.Init(); err != nil {
		t.Fatal(err)
	}
	today := time.Date(2026, 12, 14, 9, 0, 0, 0, time.Local)
	one := pantryMessage([]db.PantryItem{{Name: "Lapte", AvailableQuantity: 1, ExpiresOn: "2026-12-15"}}, today, "ro")
	if one.Title != "Un produs a expirat sau expiră curând" || one.Body != "Expiră curând: Lapte" {
		t.Fatalf("one product: %+v", one)
	}
	two := pantryMessage([]db.PantryItem{
		{Name: "Iaurt", AvailableQuantity: 1, ExpiresOn: "2026-12-10"},
		{Name: "Ouă", AvailableQuantity: 4, ExpiresOn: "2026-12-16"},
		{Name: "Orez", AvailableQuantity: 1, ExpiresOn: "2027-12-16"},
	}, today, "ro")
	if two.Title != "2 produse au expirat sau expiră curând" || two.Body != "Au expirat: Iaurt\nExpiră curând: Ouă" {
		t.Fatalf("two products: %+v", two)
	}
	if pantryMessage([]db.PantryItem{{Name: "Orez", AvailableQuantity: 1, ExpiresOn: "2027-12-16"}}, today, "ro") != nil {
		t.Fatal("nothing to report should give no message")
	}
}

// Web Push refuses payloads over 4 KB, so a long list of names must not make
// the whole notification fail.
func TestPantryMessageFitsInAPush(t *testing.T) {
	if err := i18n.Init(); err != nil {
		t.Fatal(err)
	}
	today := time.Date(2026, 12, 14, 9, 0, 0, 0, time.Local)
	var items []db.PantryItem
	for i := 0; i < 200; i++ {
		name := fmt.Sprintf("%03d %s", i, strings.Repeat("ă", 98)) // 200 bytes, the longest name allowed
		items = append(items, db.PantryItem{Name: name, AvailableQuantity: 1, ExpiresOn: "2026-12-10"})
		items = append(items, db.PantryItem{Name: name, AvailableQuantity: 1, ExpiresOn: "2026-12-15"})
	}
	message := pantryMessage(items, today, "ro")
	payload, _ := json.Marshal(message)
	if len(payload) > 3500 {
		t.Fatalf("payload is %d bytes", len(payload))
	}
	if message.Title != "400 produse au expirat sau expiră curând" || !strings.Contains(message.Body, "000 ") || !strings.Contains(message.Body, ", …") {
		t.Fatalf("message: %+v", message)
	}
}
