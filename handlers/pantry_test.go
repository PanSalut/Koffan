package handlers

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"shopping-list/db"
	"shopping-list/i18n"

	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/template/html/v2"
)

// pageApp is authApp with the real templates, layout and template functions,
// so page tests catch template errors.
func pageApp(t *testing.T) *fiber.App {
	t.Helper()
	if err := i18n.Init(); err != nil {
		t.Fatal(err)
	}
	engine := html.NewFileSystem(http.Dir("../templates"), ".html")
	engine.AddFuncMap(TemplateFuncs())
	app := fiber.New(fiber.Config{Views: engine, ViewsLayout: "layout"})
	app.Use(AuthMiddleware)
	RegisterRoutes(app)
	return app
}

// fixPantryClock pins "today" for the pantry.
func fixPantryClock(t *testing.T, day string) {
	t.Helper()
	now, err := time.ParseInLocation(db.PantryDateLayout, day, time.Local)
	if err != nil {
		t.Fatal(err)
	}
	pantryNow = func() time.Time { return now.Add(10 * time.Hour) }
	t.Cleanup(func() { pantryNow = time.Now })
}

func pantryOf(t *testing.T, workspaceID int64) []db.PantryItem {
	t.Helper()
	items, err := db.GetPantryItems(workspaceID)
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func TestPantryHTTPAddUseDeleteAndValidation(t *testing.T) {
	t.Setenv("MULTI_USER", "true")
	initTestDatabase(t)
	fixPantryClock(t, "2026-12-14")
	a := newGuardHousehold(t, "alpha")
	session := sessionFor(t, a.user, a.workspace.ID)
	app := pageApp(t)

	if home := authDo(t, app, session, "GET", "/", nil, nil); home.status != http.StatusOK || !strings.Contains(home.body, `href="/pantry"`) {
		t.Fatalf("home page has no pantry link: %d", home.status)
	}
	page := authDo(t, app, session, "GET", "/pantry", nil, nil)
	if page.status != http.StatusOK || !strings.Contains(page.body, "t('pantry.empty')") {
		t.Fatalf("GET /pantry (empty): %d %s", page.status, page.body)
	}

	add := func(form url.Values) authResult {
		return authDo(t, app, session, "POST", "/pantry", form, nil)
	}
	r := add(url.Values{"name": {"  Milk "}, "quantity": {"2"}, "expires_on": {"2026-12-16"}})
	if r.status != http.StatusSeeOther || r.location != "/pantry?notice=added" {
		t.Fatalf("add: %d %q", r.status, r.location)
	}
	r = add(url.Values{"name": {"milk"}, "quantity": {"1"}, "expires_on": {"2026-12-30"}})
	if r.location != "/pantry?notice=restocked" {
		t.Fatalf("restock: %q", r.location)
	}
	items := pantryOf(t, a.workspace.ID)
	if len(items) != 1 || items[0].Name != "Milk" || items[0].HistoricQuantity != 3 || items[0].AvailableQuantity != 3 || items[0].Holder != "alpha" {
		t.Fatalf("pantry = %+v", items)
	}
	page = authDo(t, app, session, "GET", "/pantry", nil, nil)
	for _, want := range []string{`data-pantry-id="` + items[0].ID + `"`, `data-status="ok"`, "30.12.2026", `data-holder="alpha"`, "historic: 3"} {
		if !strings.Contains(page.body, want) {
			t.Errorf("pantry page lacks %q", want)
		}
	}

	long := make([]rune, MaxItemNameLength+1)
	for i := range long {
		long[i] = 'ă'
	}
	for _, bad := range []struct {
		form url.Values
		code string
	}{
		{url.Values{"name": {"  "}, "quantity": {"1"}, "expires_on": {"2026-12-16"}}, "name"},
		{url.Values{"name": {string(long)}, "quantity": {"1"}, "expires_on": {"2026-12-16"}}, "name"},
		{url.Values{"name": {"Eggs"}, "quantity": {"0"}, "expires_on": {"2026-12-16"}}, "quantity"},
		{url.Values{"name": {"Eggs"}, "quantity": {"1000"}, "expires_on": {"2026-12-16"}}, "quantity"},
		{url.Values{"name": {"Eggs"}, "quantity": {"x"}, "expires_on": {"2026-12-16"}}, "quantity"},
		{url.Values{"name": {"Eggs"}, "quantity": {"1"}, "expires_on": {"16.12.2026"}}, "date"},
	} {
		if r := add(bad.form); r.location != "/pantry?error="+bad.code {
			t.Errorf("%v: %q, want error=%s", bad.form, r.location, bad.code)
		}
	}
	if n := len(pantryOf(t, a.workspace.ID)); n != 1 {
		t.Fatalf("invalid adds stored something: %d items", n)
	}

	id := items[0].ID
	r = authDo(t, app, session, "POST", "/pantry/"+id+"/use", url.Values{"back": {"/pantry/shopping"}}, nil)
	if r.status != http.StatusSeeOther || r.location != "/pantry/shopping?notice=used" {
		t.Fatalf("use: %d %q", r.status, r.location)
	}
	// "back" cannot send the browser anywhere else.
	r = authDo(t, app, session, "POST", "/pantry/"+id+"/use", url.Values{"back": {"https://evil.example/"}}, nil)
	if r.location != "/pantry?notice=used" {
		t.Fatalf("open redirect: %q", r.location)
	}
	if got := pantryOf(t, a.workspace.ID)[0]; got.AvailableQuantity != 1 || got.HistoricQuantity != 3 {
		t.Fatalf("after 2 uses: %+v", got)
	}

	r = authDo(t, app, session, "POST", "/pantry/"+id+"/delete", url.Values{}, nil)
	if r.location != "/pantry?notice=deleted" || len(pantryOf(t, a.workspace.ID)) != 0 {
		t.Fatalf("delete: %q", r.location)
	}
}

func TestPantryIsScopedToTheWorkspace(t *testing.T) {
	t.Setenv("MULTI_USER", "true")
	initTestDatabase(t)
	a := newGuardHousehold(t, "alpha")
	b := newGuardHousehold(t, "beta")
	app := authApp()
	sessionB := sessionFor(t, b.user, b.workspace.ID)

	theirs, _, err := db.AddPantryItem(a.workspace.ID, "alpha", "Cheese", 4, "2026-12-20")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/pantry/" + theirs.ID + "/use", "/pantry/" + theirs.ID + "/delete", "/pantry/not-a-uuid/use"} {
		if r := authDo(t, app, sessionB, "POST", path, url.Values{}, nil); r.status != http.StatusNotFound {
			t.Errorf("POST %s from another workspace: %d", path, r.status)
		}
	}
	if got, err := db.GetPantryItem(theirs.ID); err != nil || got.AvailableQuantity != 4 {
		t.Fatalf("foreign item changed: %+v %v", got, err)
	}
	if r := authDo(t, app, "", "GET", "/pantry", nil, nil); r.status != http.StatusFound || r.location != "/login" {
		t.Fatalf("anonymous GET /pantry: %d %q", r.status, r.location)
	}
}

func TestShoppingSuggestionsAndAddToList(t *testing.T) {
	t.Setenv("MULTI_USER", "true")
	initTestDatabase(t)
	fixPantryClock(t, "2026-12-14")
	a := newGuardHousehold(t, "alpha") // has "alpha list" with "alpha section"
	b := newGuardHousehold(t, "beta")
	session := sessionFor(t, a.user, a.workspace.ID)
	app := pageApp(t)
	ws := a.workspace.ID

	add := func(name string, qty int, expires string) *db.PantryItem {
		item, _, err := db.AddPantryItem(ws, "alpha", name, qty, expires)
		if err != nil {
			t.Fatal(err)
		}
		return item
	}
	fine := add("Rice", 1, "2027-06-01")
	soon := add("Milk", 2, "2026-12-16")
	add("Milk", 4, "2026-12-16")          // bought twice: usually 3
	eggs := add("Eggs", 10, "2026-12-16") // more units than milk, but bought only once
	expired := add("Yogurt", 1, "2026-12-10")
	empty := add("Bread", 1, "2027-01-01")
	if _, err := db.UsePantryItem(empty.ID, 1); err != nil {
		t.Fatal(err)
	}
	gone := add("Cheese", 1, "2026-12-01")
	if err := db.SetPantryDismissed(gone.ID, true); err != nil {
		t.Fatal(err)
	}

	page := authDo(t, app, session, "GET", "/pantry/shopping", nil, nil)
	if page.status != http.StatusOK {
		t.Fatalf("GET /pantry/shopping: %d %s", page.status, page.body)
	}
	// Expired, then ran out, then expires soon, and within a reason the product
	// bought more often first; fine and dismissed items are not suggested.
	order := []string{expired.ID, empty.ID, soon.ID, eggs.ID}
	last := -1
	for _, id := range order {
		at := strings.Index(page.body, `data-suggestion-id="`+id+`"`)
		if at < 0 || at < last {
			t.Fatalf("suggestion %s missing or out of order", id)
		}
		last = at
	}
	for _, id := range []string{fine.ID, gone.ID} {
		if strings.Contains(page.body, id) {
			t.Errorf("%s should not be suggested", id)
		}
	}
	if !strings.Contains(page.body, "count: 3, times: 2") {
		t.Error("usual quantity of Milk should be 3 over 2 purchases")
	}

	toList := func(id string, listID int64) authResult {
		return authDo(t, app, session, "POST", "/pantry/"+id+"/to-list",
			url.Values{"list_id": {strconv.FormatInt(listID, 10)}, "back": {"/pantry/shopping"}}, nil)
	}
	listItem := func(listID int64, name string) *db.Item {
		sectionID, existing, err := db.PantryListTarget(ws, listID, name)
		if err != nil || existing == nil {
			t.Fatalf("%s not on list %d (section %d): %v", name, listID, sectionID, err)
		}
		return existing
	}

	// Another household's list is refused and nothing changes.
	if r := toList(soon.ID, b.list.ID); r.location != "/pantry/shopping?error=list" {
		t.Fatalf("foreign list: %q", r.location)
	}
	if r := toList(soon.ID, a.list.ID); r.location != "/pantry/shopping?notice=to_list" {
		t.Fatalf("to list: %q", r.location)
	}
	milk := listItem(a.list.ID, "milk")
	if milk.SectionID != a.section.ID || milk.Quantity != 3 || milk.Completed {
		t.Fatalf("milk on list = %+v", milk)
	}
	if got, _ := db.GetPantryItem(soon.ID); !got.Dismissed {
		t.Fatal("suggestion should be gone after adding to the list")
	}
	// Already on the list (still unchecked): nothing is duplicated.
	if r := toList(soon.ID, a.list.ID); r.location != "/pantry/shopping?notice=already_on_list" {
		t.Fatalf("second add: %q", r.location)
	}
	// Checked off in the store: adding again unchecks it.
	if _, _, err := db.SetItemCompleted(milk.ID, true); err != nil {
		t.Fatal(err)
	}
	if r := toList(soon.ID, a.list.ID); r.location != "/pantry/shopping?notice=to_list" {
		t.Fatalf("re-add: %q", r.location)
	}
	if again := listItem(a.list.ID, "Milk"); again.ID != milk.ID || again.Completed {
		t.Fatalf("milk should be unchecked again: %+v", again)
	}

	// A list without sections gets a "From the pantry" section.
	bare, err := db.CreateList(ws, "Bare", "")
	if err != nil {
		t.Fatal(err)
	}
	if r := toList(expired.ID, bare.ID); r.location != "/pantry/shopping?notice=to_list" {
		t.Fatalf("bare list: %q", r.location)
	}
	sections, _ := db.GetSectionsByList(bare.ID)
	if len(sections) != 1 || sections[0].Name != "From the pantry" || listItem(bare.ID, "Yogurt").SectionID != sections[0].ID {
		t.Fatalf("bare list sections = %+v", sections)
	}

	// Dismiss, then restock: the suggestion comes back.
	if err := db.SetPantryDismissed(eggs.ID, true); err != nil {
		t.Fatal(err)
	}
	if r := authDo(t, app, session, "POST", "/pantry/"+empty.ID+"/dismiss", url.Values{"back": {"/pantry/shopping"}}, nil); r.location != "/pantry/shopping?notice=dismissed" {
		t.Fatalf("dismiss: %q", r.location)
	}
	page = authDo(t, app, session, "GET", "/pantry/shopping", nil, nil)
	if strings.Contains(page.body, "data-suggestion-id") {
		t.Fatalf("everything was handled, page still suggests: %s", page.body)
	}
	add("Bread", 2, "2026-12-15")
	if got, _ := db.GetPantryItem(empty.ID); got.Dismissed || got.AvailableQuantity != 2 {
		t.Fatalf("restocked bread = %+v", got)
	}
}
