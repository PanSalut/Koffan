package handlers

import (
	"log"
	"os"
	"shopping-list/db"
	"shopping-list/i18n"
	"shopping-list/webhook"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v2"
)

// MaxPantryQuantity keeps typos like 10000 out of the pantry.
const MaxPantryQuantity = 999

// PantrySoonDays is how many days before its expiration date an item counts
// as "expires soon" (PANTRY_SOON_DAYS, default 3).
func PantrySoonDays() int {
	if n, err := strconv.Atoi(os.Getenv("PANTRY_SOON_DAYS")); err == nil && n >= 0 && n <= 60 {
		return n
	}
	return 3
}

// pantryNow is the clock the pantry uses; tests replace it.
var pantryNow = time.Now

// pantryRow is a pantry item prepared for the templates.
type pantryRow struct {
	db.PantryItem
	Status   string
	DaysLeft int
	Expires  string // dd.mm.yyyy
}

func pantryRows(items []db.PantryItem) []pantryRow {
	today, soon := pantryNow(), PantrySoonDays()
	rows := make([]pantryRow, 0, len(items))
	for _, item := range items {
		expires := item.ExpiresOn
		if t, err := time.Parse(db.PantryDateLayout, item.ExpiresOn); err == nil {
			expires = t.Format("02.01.2006")
		}
		rows = append(rows, pantryRow{item, item.Status(today, soon), item.DaysLeft(today), expires})
	}
	return rows
}

// RequirePantryItem guards routes with an :id that names a pantry item. Unknown
// and foreign IDs get the same 404, as with the other guards.
func RequirePantryItem(c *fiber.Ctx) error {
	if db.WorkspaceOfPantryItem(c.Params("id")) != WorkspaceID(c) {
		return notFound(c)
	}
	return c.Next()
}

// pantryRedirect sends the browser back to a pantry page with a notice or error
// code that the page translates. "back" may only name a pantry page.
func pantryRedirect(c *fiber.Ctx, kind, code string) error {
	back := c.FormValue("back")
	if back != "/pantry/shopping" {
		back = "/pantry"
	}
	if code != "" {
		back += "?" + kind + "=" + code
	}
	return c.Redirect(back, fiber.StatusSeeOther)
}

var (
	pantryErrors  = codeSet("name", "quantity", "date", "list", "failed")
	pantryNotices = codeSet("added", "restocked", "used", "deleted", "dismissed", "to_list", "already_on_list")
)

func codeSet(codes ...string) map[string]bool {
	set := make(map[string]bool, len(codes))
	for _, code := range codes {
		set[code] = true
	}
	return set
}

// GetPantryPage shows the household's pantry (the "consulting interface").
func GetPantryPage(c *fiber.Ctx) error {
	items, err := db.GetPantryItems(WorkspaceID(c))
	if err != nil {
		return sendError(c, 500, "error.fetch_failed")
	}
	rows := pantryRows(items)
	toBuy := 0
	for _, r := range rows {
		if r.Status != db.PantryOK && !r.Dismissed {
			toBuy++
		}
	}
	return c.Render("pantry", withPageI18n(c, fiber.Map{
		"Items":    rows,
		"ToBuy":    toBuy,
		"Today":    pantryNow().Format(db.PantryDateLayout),
		"SoonDays": PantrySoonDays(),
		"Error":    knownCode(pantryErrors, c.Query("error")),
		"Notice":   knownCode(pantryNotices, c.Query("notice")),
	}))
}

// AddPantryItem stores a purchase, or restocks the product if it exists.
func AddPantryItem(c *fiber.Ctx) error {
	name := strings.TrimSpace(c.FormValue("name"))
	// Same limit, counted the same way (bytes), as an item on a list: a pantry product can become one.
	if name == "" || len(name) > MaxItemNameLength {
		return pantryRedirect(c, "error", "name")
	}
	quantity, err := strconv.Atoi(c.FormValue("quantity", "1"))
	if err != nil || quantity < 1 || quantity > MaxPantryQuantity {
		return pantryRedirect(c, "error", "quantity")
	}
	expires := c.FormValue("expires_on")
	if _, err := time.Parse(db.PantryDateLayout, expires); err != nil {
		return pantryRedirect(c, "error", "date")
	}

	holder := ""
	if user := CurrentUser(c); user != nil {
		holder = user.Username
	}
	_, restocked, err := db.AddPantryItem(WorkspaceID(c), holder, name, quantity, expires)
	if err != nil {
		log.Printf("[PANTRY] add %q: %v", name, err)
		return pantryRedirect(c, "error", "failed")
	}
	if restocked {
		return pantryRedirect(c, "notice", "restocked")
	}
	return pantryRedirect(c, "notice", "added")
}

// UsePantryItem marks some of an item as used (default 1).
func UsePantryItem(c *fiber.Ctx) error {
	amount, err := strconv.Atoi(c.FormValue("amount", "1"))
	if err != nil || amount < 1 || amount > MaxPantryQuantity {
		return pantryRedirect(c, "error", "quantity")
	}
	if _, err := db.UsePantryItem(c.Params("id"), amount); err != nil {
		return pantryRedirect(c, "error", "failed")
	}
	return pantryRedirect(c, "notice", "used")
}

// DeletePantryItem removes a product from the pantry.
func DeletePantryItem(c *fiber.Ctx) error {
	if err := db.DeletePantryItem(c.Params("id")); err != nil {
		return pantryRedirect(c, "error", "failed")
	}
	return pantryRedirect(c, "notice", "deleted")
}

// suggestionOrder puts the most urgent reasons to buy first.
var suggestionOrder = map[string]int{db.PantryExpired: 0, db.PantryEmpty: 1, db.PantrySoon: 2}

// GetShoppingSuggestions shows what the household should buy: products that
// expired, ran out or expire soon, unless the suggestion was removed. Within a
// reason, products bought more often come first.
func GetShoppingSuggestions(c *fiber.Ctx) error {
	items, err := db.GetPantryItems(WorkspaceID(c))
	if err != nil {
		return sendError(c, 500, "error.fetch_failed")
	}
	suggestions := []pantryRow{}
	for _, r := range pantryRows(items) {
		if r.Status != db.PantryOK && !r.Dismissed {
			suggestions = append(suggestions, r)
		}
	}
	sort.SliceStable(suggestions, func(i, j int) bool {
		a, b := suggestions[i], suggestions[j]
		if suggestionOrder[a.Status] != suggestionOrder[b.Status] {
			return suggestionOrder[a.Status] < suggestionOrder[b.Status]
		}
		if a.Purchases != b.Purchases {
			return a.Purchases > b.Purchases
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
	lists, err := db.GetAllLists(WorkspaceID(c))
	if err != nil {
		return sendError(c, 500, "error.fetch_failed")
	}
	var activeList int64
	if active, err := db.GetActiveList(WorkspaceID(c)); err == nil {
		activeList = active.ID
	}
	return c.Render("pantry_shopping", withPageI18n(c, fiber.Map{
		"Suggestions": suggestions,
		"Lists":       lists,
		"ActiveList":  activeList,
		"SoonDays":    PantrySoonDays(),
		"Error":       knownCode(pantryErrors, c.Query("error")),
		"Notice":      knownCode(pantryNotices, c.Query("notice")),
	}))
}

// DismissPantrySuggestion removes a product from the shopping suggestions until
// it is bought again.
func DismissPantrySuggestion(c *fiber.Ctx) error {
	if err := db.SetPantryDismissed(c.Params("id"), true); err != nil {
		return pantryRedirect(c, "error", "failed")
	}
	return pantryRedirect(c, "notice", "dismissed")
}

// AddPantryItemToList puts a suggested product on a Koffan shopping list, in
// the usual quantity, and removes the suggestion. A product already on the
// list is left alone; a checked-off one is unchecked again.
func AddPantryItemToList(c *fiber.Ctx) error {
	listID, err := strconv.ParseInt(c.FormValue("list_id"), 10, 64)
	if err != nil || !OwnsList(c, listID) {
		return pantryRedirect(c, "error", "list")
	}
	item, err := db.GetPantryItem(c.Params("id"))
	if err != nil {
		return pantryRedirect(c, "error", "failed")
	}
	sectionID, existing, err := db.PantryListTarget(WorkspaceID(c), listID, item.Name)
	if err != nil {
		log.Printf("[PANTRY] list target for %q: %v", item.Name, err)
		return pantryRedirect(c, "error", "failed")
	}

	notice := "to_list"
	switch {
	case existing != nil && !existing.Completed:
		notice = "already_on_list"
	case existing != nil:
		reactivated, err := db.ReactivateItem(existing.ID, existing.Description, item.UsualQuantity())
		if err != nil {
			return pantryRedirect(c, "error", "failed")
		}
		db.SaveItemHistory(WorkspaceID(c), item.Name, existing.SectionID)
		BroadcastUpdate(c, "item_toggled", reactivated)
		NotifyItemWebhook(webhook.EventItemUpdated, reactivated)
	default:
		if sectionID == 0 {
			section, err := db.CreateSectionForList(listID, i18n.Get(getLang(c), "pantry.section_name"))
			if err != nil {
				return pantryRedirect(c, "error", "failed")
			}
			BroadcastUpdate(c, "section_created", section)
			sectionID = section.ID
		}
		created, err := db.CreateItem(sectionID, item.Name, "", item.UsualQuantity())
		if err != nil {
			return pantryRedirect(c, "error", "failed")
		}
		db.SaveItemHistory(WorkspaceID(c), item.Name, sectionID)
		BroadcastUpdate(c, "item_created", created)
		NotifyItemWebhook(webhook.EventItemCreated, created)
	}
	if err := db.SetPantryDismissed(item.ID, true); err != nil {
		return pantryRedirect(c, "error", "failed")
	}
	return pantryRedirect(c, "notice", notice)
}
