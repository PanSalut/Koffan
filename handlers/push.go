package handlers

import (
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"os"
	"shopping-list/db"
	"shopping-list/i18n"
	"strconv"
	"strings"
	"sync"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
	"github.com/gofiber/fiber/v2"
)

// Push notifications for the pantry (Web Push with VAPID). The keys are made
// on first use and kept in the database, so there is nothing to configure.

var vapidMu sync.Mutex

// vapidKeys returns the server's VAPID key pair, creating it once.
func vapidKeys() (public, private string, err error) {
	vapidMu.Lock()
	defer vapidMu.Unlock()
	public, err = db.GetSetting("vapid_public")
	if err != nil {
		return "", "", err
	}
	private, err = db.GetSetting("vapid_private")
	if err != nil || (public != "" && private != "") {
		return public, private, err
	}
	private, public, err = webpush.GenerateVAPIDKeys()
	if err != nil {
		return "", "", err
	}
	if err = db.SetSetting("vapid_private", private); err == nil {
		err = db.SetSetting("vapid_public", public)
	}
	return public, private, err
}

// pushHosts are the push services browsers use. The server sends requests to
// the endpoint a browser gives it, so only these hosts are accepted; otherwise
// a signed-in user could make the server call any address (SSRF).
var pushHosts = []string{
	"fcm.googleapis.com",                // Chrome, Edge, Opera, Samsung
	"updates.push.services.mozilla.com", // Firefox
	"push.services.mozilla.com",
	"web.push.apple.com", // Safari
	"notify.windows.com", // legacy Edge
}

// pushHTTPClient sends the notifications; tests point it at a fake push service.
var pushHTTPClient webpush.HTTPClient = &http.Client{Timeout: 15 * time.Second}

func validPushEndpoint(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.User != nil || len(endpoint) > 2048 {
		return false
	}
	host := strings.ToLower(u.Hostname())
	for _, allowed := range pushHosts {
		if host == allowed || strings.HasSuffix(host, "."+allowed) {
			return true
		}
	}
	return false
}

// GetPushKey gives the browser the public key it subscribes with, and whether
// the endpoint it already has (if any) is subscribed in this workspace.
func GetPushKey(c *fiber.Ctx) error {
	public, _, err := vapidKeys()
	if err != nil {
		log.Printf("[PUSH] VAPID keys: %v", err)
		return c.Status(500).JSON(fiber.Map{"error": "push_unavailable"})
	}
	endpoint := c.Query("endpoint")
	subscribed := endpoint != "" && db.HasPushSubscription(endpoint, WorkspaceID(c))
	if subscribed {
		// The pantry page asks on every visit, so a new language choice reaches the notifications.
		db.SetPushLang(endpoint, WorkspaceID(c), pushLang(c))
	}
	return c.JSON(fiber.Map{"key": public, "subscribed": subscribed})
}

// pushLang is the language the browser chose, or "" to follow DEFAULT_LANG.
func pushLang(c *fiber.Ctx) string {
	if lang := c.Cookies("lang"); lang != "" {
		return i18n.ResolveLang(lang)
	}
	return ""
}

type pushSubscriptionBody struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
}

// SubscribePush stores the browser's subscription for this workspace.
func SubscribePush(c *fiber.Ctx) error {
	var body pushSubscriptionBody
	if err := json.Unmarshal(c.Body(), &body); err != nil || !validPushEndpoint(body.Endpoint) ||
		body.Keys.P256dh == "" || body.Keys.Auth == "" || len(body.Keys.P256dh) > 200 || len(body.Keys.Auth) > 100 {
		return c.Status(400).JSON(fiber.Map{"error": "invalid_subscription"})
	}
	var userID int64
	if user := CurrentUser(c); user != nil {
		userID = user.ID
	}
	if err := db.SavePushSubscription(db.PushSubscription{
		Endpoint: body.Endpoint, WorkspaceID: WorkspaceID(c), UserID: userID, P256dh: body.Keys.P256dh, Auth: body.Keys.Auth,
		Lang: pushLang(c),
	}); err != nil {
		return c.Status(500).JSON(fiber.Map{"error": "save_failed"})
	}
	return c.JSON(fiber.Map{"subscribed": true})
}

// UnsubscribePush forgets the browser's subscription in this workspace.
func UnsubscribePush(c *fiber.Ctx) error {
	var body pushSubscriptionBody
	if err := json.Unmarshal(c.Body(), &body); err != nil || body.Endpoint == "" {
		return c.Status(400).JSON(fiber.Map{"error": "invalid_subscription"})
	}
	if err := db.DeletePushSubscription(body.Endpoint, WorkspaceID(c)); err != nil {
		return c.Status(500).JSON(fiber.Map{"error": "delete_failed"})
	}
	return c.JSON(fiber.Map{"subscribed": false})
}

// TestPush runs the expiration check for this workspace now, so the household
// sees a notification right away (or a "nothing expires" one).
func TestPush(c *fiber.Ctx) error {
	today := pantryNow()
	watch, err := db.PantryItemsToWatch(today.AddDate(0, 0, PantrySoonDays()).Format(db.PantryDateLayout), WorkspaceID(c))
	if err != nil {
		return c.Status(500).JSON(fiber.Map{"error": "check_failed"})
	}
	items := watch[WorkspaceID(c)]
	sent := sendPush(WorkspaceID(c), func(lang string) *pushMessage {
		if message := pantryMessage(items, today, lang); message != nil {
			return message
		}
		return &pushMessage{Title: pushText(lang, "push_all_good"), Body: pushText(lang, "push_all_good_body", "days", strconv.Itoa(PantrySoonDays())), URL: "/pantry", Tag: "pantry"}
	})
	return c.JSON(fiber.Map{"sent": sent})
}

type pushMessage struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	URL   string `json:"url"`
	Tag   string `json:"tag"`
}

// pushText is a notification text in a browser's language ("" = DEFAULT_LANG).
func pushText(lang, key string, params ...string) string {
	if lang == "" {
		lang = i18n.GetDefaultLang()
	}
	text := i18n.Get(lang, "pantry."+key)
	for i := 0; i+1 < len(params); i += 2 {
		text = strings.ReplaceAll(text, "{{"+params[i]+"}}", params[i+1])
	}
	return text
}

// pantryMessage sums up what needs attention; nil when nothing does.
func pantryMessage(items []db.PantryItem, today time.Time, lang string) *pushMessage {
	var expired, soon []string
	for _, item := range items {
		switch item.Status(today, PantrySoonDays()) {
		case db.PantryExpired:
			expired = append(expired, item.Name)
		case db.PantrySoon:
			soon = append(soon, item.Name)
		}
	}
	if len(expired)+len(soon) == 0 {
		return nil
	}
	var lines []string
	if len(expired) > 0 {
		lines = append(lines, pushText(lang, "push_expired", "names", joinNames(expired)))
	}
	if len(soon) > 0 {
		lines = append(lines, pushText(lang, "push_soon", "names", joinNames(soon)))
	}
	title := pushText(lang, "push_title", "count", strconv.Itoa(len(expired)+len(soon)))
	if len(expired)+len(soon) == 1 {
		title = pushText(lang, "push_title_one") // several languages word "one" differently from "several"
	}
	return &pushMessage{
		Title: title,
		Body:  strings.Join(lines, "\n"),
		URL:   "/pantry/shopping",
		Tag:   "pantry",
	}
}

// maxNamesBytes keeps a notification under the 4 KB Web Push limit: both name
// lines together stay near 3 KB, whatever the names. Past it the list ends in
// "…"; the title still gives the full count.
const maxNamesBytes = 1500

func joinNames(names []string) string {
	text := ""
	for i, name := range names {
		next := name
		if i > 0 {
			next = text + ", " + name
		}
		if i > 0 && len(next) > maxNamesBytes {
			return text + ", …"
		}
		text = next
	}
	return text
}

// sendPush delivers a message to every browser subscribed in the workspace, in
// each browser's language, and returns how many accepted it. build makes the
// message for a language. Subscriptions the push service no longer knows
// (404, 410) are removed.
func sendPush(workspaceID int64, build func(lang string) *pushMessage) int {
	subs, err := db.PushSubscriptions(workspaceID)
	if err != nil || len(subs) == 0 {
		return 0
	}
	public, private, err := vapidKeys()
	if err != nil {
		log.Printf("[PUSH] VAPID keys: %v", err)
		return 0
	}
	payloads := map[string][]byte{}
	subject := os.Getenv("PUSH_SUBJECT")
	if subject == "" {
		subject = "https://github.com/PanSalut/Koffan"
	}
	sent := 0
	for _, s := range subs {
		payload, ok := payloads[s.Lang]
		if !ok {
			payload, _ = json.Marshal(build(s.Lang))
			payloads[s.Lang] = payload
		}
		resp, err := webpush.SendNotification(payload, &webpush.Subscription{
			Endpoint: s.Endpoint, Keys: webpush.Keys{P256dh: s.P256dh, Auth: s.Auth},
		}, &webpush.Options{
			HTTPClient: pushHTTPClient, Subscriber: subject, TTL: 12 * 3600, Topic: "pantry",
			Urgency: webpush.UrgencyNormal, VAPIDPublicKey: public, VAPIDPrivateKey: private,
		})
		if err != nil {
			log.Printf("[PUSH] send to workspace %d: %v", workspaceID, err)
			continue
		}
		resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
			db.DeletePushSubscription(s.Endpoint, 0)
		case resp.StatusCode >= 200 && resp.StatusCode < 300:
			sent++
		default:
			log.Printf("[PUSH] push service answered %d for workspace %d", resp.StatusCode, workspaceID)
		}
	}
	return sent
}

// pantryCheckHour is when the daily check runs (PANTRY_CHECK_HOUR, default 9).
func pantryCheckHour() int {
	if h, err := strconv.Atoi(os.Getenv("PANTRY_CHECK_HOUR")); err == nil && h >= 0 && h <= 23 {
		return h
	}
	return 9
}

// RunDailyPantryCheck sends each household its expiration notification once a
// day, at or after the check hour. The date of the last run is stored, so a
// restart does not send it twice and a server that was off at 9 catches up.
func RunDailyPantryCheck(now time.Time) (ran bool) {
	today := now.Format(db.PantryDateLayout)
	if now.Hour() < pantryCheckHour() {
		return false
	}
	if last, err := db.GetSetting("pantry_last_check"); err != nil || last == today {
		return false
	}
	// Mark first: if sending fails half-way, people do not get duplicates.
	if err := db.SetSetting("pantry_last_check", today); err != nil {
		log.Printf("[PUSH] daily check: %v", err)
		return false
	}
	watch, err := db.PantryItemsToWatch(now.AddDate(0, 0, PantrySoonDays()).Format(db.PantryDateLayout), 0)
	if err != nil {
		log.Printf("[PUSH] daily check: %v", err)
		return true
	}
	for workspaceID, items := range watch {
		if pantryMessage(items, now, "") == nil {
			continue
		}
		sent := sendPush(workspaceID, func(lang string) *pushMessage { return pantryMessage(items, now, lang) })
		log.Printf("[PUSH] daily check: workspace %d, %d products, %d devices notified", workspaceID, len(items), sent)
	}
	log.Printf("[PUSH] daily check for %s done (%d households with something to report)", today, len(watch))
	return true
}

// StartPantryScheduler runs the daily check every few minutes; it only acts
// once a day.
func StartPantryScheduler() {
	go func() {
		time.Sleep(10 * time.Second)
		for {
			RunDailyPantryCheck(time.Now())
			time.Sleep(5 * time.Minute)
		}
	}()
}
