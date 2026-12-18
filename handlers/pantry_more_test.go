package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"shopping-list/db"
	"shopping-list/i18n"

	"github.com/gofiber/fiber/v2"
)

// jsonWithLang posts JSON (or GETs when body is nil) with the lang cookie the
// language picker sets.
func jsonWithLang(t *testing.T, app *fiber.App, session, lang, method, path string, body any) (int, string) {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		reader = bytes.NewReader(data)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: session})
	if lang != "" {
		req.AddCookie(&http.Cookie{Name: "lang", Value: lang})
	}
	resp, err := app.Test(req, 30_000)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	buf.ReadFrom(resp.Body)
	return resp.StatusCode, buf.String()
}

// pushTo finds the decrypted message the fake push service got for a browser.
func pushTo(t *testing.T, fake *fakePushService, browser fakeBrowser) pushMessage {
	t.Helper()
	for i, req := range fake.requests {
		if req.URL.String() == browser.endpoint {
			return browser.decrypt(t, fake.bodies[i])
		}
	}
	t.Fatalf("nothing was sent to %s", browser.endpoint)
	return pushMessage{}
}

func TestPushFollowsEachBrowsersLanguage(t *testing.T) {
	t.Setenv("MULTI_USER", "true")
	initTestDatabase(t)
	if err := i18n.Init(); err != nil {
		t.Fatal(err)
	}
	fixPantryClock(t, "2026-12-14")
	fake := useFakePushService(t)
	a := newGuardHousehold(t, "alpha")
	session := sessionFor(t, a.user, a.workspace.ID)
	app := authApp()

	phone := newFakeBrowser(t, "https://fcm.googleapis.com/fcm/send/ro-phone")
	laptop := newFakeBrowser(t, "https://updates.push.services.mozilla.com/wpush/v2/default-laptop")
	if status, body := jsonWithLang(t, app, session, "ro", "POST", "/pantry/push/subscribe", phone.subscription()); status != 200 {
		t.Fatalf("subscribe phone: %d %s", status, body)
	}
	if status, body := jsonWithLang(t, app, session, "", "POST", "/pantry/push/subscribe", laptop.subscription()); status != 200 {
		t.Fatalf("subscribe laptop: %d %s", status, body)
	}

	// Nothing expires: each browser hears it in its own language.
	if status, body := jsonWithLang(t, app, session, "", "POST", "/pantry/push/test", nil); status != 200 || !strings.Contains(body, `"sent":2`) {
		t.Fatalf("test push: %d %s", status, body)
	}
	if got := pushTo(t, fake, phone).Title; got != "Notificările funcționează" {
		t.Fatalf("Romanian phone got %q", got)
	}
	if got := pushTo(t, fake, laptop).Title; got != "Notifications work" {
		t.Fatalf("default laptop got %q", got)
	}

	// The laptop's user switches to Romanian; the next pantry visit updates it.
	if status, body := jsonWithLang(t, app, session, "ro", "GET", "/pantry/push/key?endpoint="+url.QueryEscape(laptop.endpoint), nil); status != 200 || !strings.Contains(body, `"subscribed":true`) {
		t.Fatalf("key: %d %s", status, body)
	}
	// An unknown language falls back to the server default instead of failing.
	other := newFakeBrowser(t, "https://fcm.googleapis.com/fcm/send/unknown-lang")
	jsonWithLang(t, app, session, "xx", "POST", "/pantry/push/subscribe", other.subscription())

	db.AddPantryItem(a.workspace.ID, "alpha", "Lapte", 1, "2026-12-15")
	fake.bodies, fake.requests = nil, nil
	if !RunDailyPantryCheck(time.Date(2026, 12, 14, 9, 30, 0, 0, time.Local)) || len(fake.bodies) != 3 {
		t.Fatalf("daily check: %d notifications", len(fake.bodies))
	}
	for _, b := range []fakeBrowser{phone, laptop} {
		if msg := pushTo(t, fake, b); msg.Title != "Un produs a expirat sau expiră curând" || msg.Body != "Expiră curând: Lapte" {
			t.Fatalf("%s got %+v", b.endpoint, msg)
		}
	}
	if msg := pushTo(t, fake, other); msg.Title != "1 product has expired or expires soon" {
		t.Fatalf("unknown language got %+v", msg)
	}
}

func TestPantryWorksWithTheSharedPassword(t *testing.T) {
	t.Setenv("MULTI_USER", "")
	os.Unsetenv("MULTI_USER")
	initTestDatabase(t)
	fixPantryClock(t, "2026-12-14")
	fake := useFakePushService(t)
	session := generateSessionID()
	if err := db.CreateUserSession(session, time.Now().Add(time.Hour).Unix(), 0, db.DefaultWorkspaceID); err != nil {
		t.Fatal(err)
	}
	app := pageApp(t)

	r := authDo(t, app, session, "POST", "/pantry", url.Values{"name": {"Milk"}, "quantity": {"2"}, "expires_on": {"2026-12-15"}}, nil)
	if r.status != http.StatusSeeOther || r.location != "/pantry?notice=added" {
		t.Fatalf("add: %d %q", r.status, r.location)
	}
	items := pantryOf(t, db.DefaultWorkspaceID)
	if len(items) != 1 || items[0].Holder != "" {
		t.Fatalf("pantry = %+v", items)
	}
	page := authDo(t, app, session, "GET", "/pantry", nil, nil)
	if page.status != 200 || !strings.Contains(page.body, "Milk") || strings.Contains(page.body, "pantry.added_by") {
		t.Fatalf("page: %d, shows a holder line without a holder", page.status)
	}

	list, _ := db.CreateList(db.DefaultWorkspaceID, "Shop", "")
	db.CreateSectionForList(list.ID, "Dairy")
	r = authDo(t, app, session, "POST", "/pantry/"+items[0].ID+"/to-list", url.Values{"list_id": {id(list.ID)}, "back": {"/pantry/shopping"}}, nil)
	if r.location != "/pantry/shopping?notice=to_list" {
		t.Fatalf("to list: %q", r.location)
	}

	browser := newFakeBrowser(t, "https://fcm.googleapis.com/fcm/send/shared")
	if status, _ := postJSON(t, app, session, "/pantry/push/subscribe", browser.subscription()); status != 200 {
		t.Fatalf("subscribe: %d", status)
	}
	if _, out := postJSON(t, app, session, "/pantry/push/test", nil); out["sent"] != float64(1) || len(fake.bodies) != 1 {
		t.Fatalf("test push: %v", out)
	}
}

func TestPantryRejectsBadInputAndEscapesNames(t *testing.T) {
	t.Setenv("MULTI_USER", "true")
	initTestDatabase(t)
	fixPantryClock(t, "2026-12-14")
	a := newGuardHousehold(t, "alpha")
	session := sessionFor(t, a.user, a.workspace.ID)
	app := pageApp(t)
	add := func(name, quantity, expires string) string {
		return authDo(t, app, session, "POST", "/pantry", url.Values{"name": {name}, "quantity": {quantity}, "expires_on": {expires}}, nil).location
	}

	for _, q := range []string{"0", "-1", "1e3", " 5", "1000", "99999999999999999999", "abc"} {
		if got := add("Rice", q, "2026-12-20"); got != "/pantry?error=quantity" {
			t.Errorf("quantity %q: %q", q, got)
		}
	}
	for _, d := range []string{"", "2026-02-30", "15.12.2026", "2026-12-15T00:00", "tomorrow"} {
		if got := add("Rice", "1", d); got != "/pantry?error=date" {
			t.Errorf("date %q: %q", d, got)
		}
	}
	// Names: the same 200-byte limit as items on a list.
	for name, want := range map[string]string{
		"   ":                       "/pantry?error=name",
		strings.Repeat("a", 200):    "/pantry?notice=added",
		strings.Repeat("b", 201):    "/pantry?error=name",
		strings.Repeat("ă", 100):    "/pantry?notice=added", // 200 bytes
		strings.Repeat("ș", 101):    "/pantry?error=name",
		"<script>alert(1)</script>": "/pantry?notice=added",
	} {
		if got := add(name, "1", "2026-12-20"); got != want {
			t.Errorf("name %.20q…: %q, want %q", name, got, want)
		}
	}
	page := authDo(t, app, session, "GET", "/pantry", nil, nil)
	if strings.Contains(page.body, "<script>alert(1)") || !strings.Contains(page.body, "&lt;script&gt;alert(1)") {
		t.Fatal("product name is not escaped on the page")
	}

	var rice db.PantryItem
	for _, item := range pantryOf(t, a.workspace.ID) {
		if item.Name == strings.Repeat("a", 200) {
			rice = item
		}
	}
	for _, amount := range []string{"0", "-2", "x", "1000"} {
		if got := authDo(t, app, session, "POST", "/pantry/"+rice.ID+"/use", url.Values{"amount": {amount}}, nil).location; got != "/pantry?error=quantity" {
			t.Errorf("use %q: %q", amount, got)
		}
	}
	authDo(t, app, session, "POST", "/pantry/"+rice.ID+"/use", url.Values{"amount": {"5"}}, nil)
	if item, _ := db.GetPantryItem(rice.ID); item.AvailableQuantity != 0 || item.HistoricQuantity != 1 {
		t.Fatalf("using more than is left: %+v", item)
	}
	// Unknown IDs answer 404 like every other guarded route.
	if r := authDo(t, app, session, "POST", "/pantry/not-a-real-id/use", nil, nil); r.status != http.StatusNotFound {
		t.Fatalf("unknown id: %d", r.status)
	}
	// A list of another household cannot be the target.
	b := newGuardHousehold(t, "beta")
	if got := authDo(t, app, session, "POST", "/pantry/"+rice.ID+"/to-list", url.Values{"list_id": {id(b.list.ID)}}, nil).location; got != "/pantry?error=list" {
		t.Fatalf("foreign list: %q", got)
	}
}

func TestPushSubscriptionsLeaveWithTheirUserAndWorkspace(t *testing.T) {
	t.Setenv("MULTI_USER", "true")
	initTestDatabase(t)
	if err := i18n.Init(); err != nil {
		t.Fatal(err)
	}
	a := newGuardHousehold(t, "alpha")
	b := newGuardHousehold(t, "beta")
	app := authApp()
	phone := newFakeBrowser(t, "https://fcm.googleapis.com/fcm/send/alpha")
	tablet := newFakeBrowser(t, "https://fcm.googleapis.com/fcm/send/beta")
	postJSON(t, app, sessionFor(t, a.user, a.workspace.ID), "/pantry/push/subscribe", phone.subscription())
	postJSON(t, app, sessionFor(t, b.user, b.workspace.ID), "/pantry/push/subscribe", tablet.subscription())
	db.AddPantryItem(b.workspace.ID, "beta", "Fish", 1, "2026-12-13")

	if err := db.DeleteUser(a.user.ID); err != nil {
		t.Fatal(err)
	}
	if db.HasPushSubscription(phone.endpoint, a.workspace.ID) {
		t.Fatal("a deleted user's browser is still subscribed")
	}
	if err := db.DeleteWorkspace(b.workspace.ID); err != nil {
		t.Fatal(err)
	}
	if db.HasPushSubscription(tablet.endpoint, b.workspace.ID) || len(pantryOf(t, b.workspace.ID)) != 0 {
		t.Fatal("a deleted workspace kept its subscriptions or pantry")
	}
}

func TestReaddingABoughtProductKeepsItsHistory(t *testing.T) {
	t.Setenv("MULTI_USER", "true")
	initTestDatabase(t)
	fixPantryClock(t, "2026-12-14")
	a := newGuardHousehold(t, "alpha")
	session := sessionFor(t, a.user, a.workspace.ID)
	app := pageApp(t)

	// "alpha milk" is on the list and checked off; the pantry says it ran out.
	db.SetItemCompleted(a.item.ID, true)
	item, _, _ := db.AddPantryItem(a.workspace.ID, "alpha", "Alpha Milk", 3, "2026-12-20")
	db.UsePantryItem(item.ID, 3)
	before := historyCount(t, a.workspace.ID, "alpha milk")

	r := authDo(t, app, session, "POST", "/pantry/"+item.ID+"/to-list", url.Values{"list_id": {id(a.list.ID)}}, nil)
	if r.location != "/pantry?notice=to_list" {
		t.Fatalf("to list: %q", r.location)
	}
	got, _ := db.GetItemByID(a.item.ID)
	if got.Completed || got.Quantity != 3 {
		t.Fatalf("item not unchecked with the usual quantity: %+v", got)
	}
	if after := historyCount(t, a.workspace.ID, "alpha milk"); after <= before {
		t.Fatalf("item history not updated: %d -> %d", before, after)
	}
}

func historyCount(t *testing.T, workspaceID int64, name string) int {
	t.Helper()
	list, err := db.GetItemHistoryList(workspaceID)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range list {
		if strings.EqualFold(h.Name, name) {
			return h.UsageCount
		}
	}
	return 0
}
