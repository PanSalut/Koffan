package api

import (
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v2"
)

func TestTokenAuthMiddleware(t *testing.T) {
	t.Setenv("API_TOKEN", "s3cret-token")
	app := fiber.New()
	app.Get("/", TokenAuthMiddleware, func(c *fiber.Ctx) error { return c.SendString("ok") })
	for _, tc := range []struct {
		header string
		status int
	}{
		{"", 401},
		{"Bearer s3cret-token", 200},
		{"bearer s3cret-token", 200},
		{"Bearer s3cret-toke", 401},
		{"Bearer s3cret-token2", 401},
		{"Bearer ", 401},
		{"Basic s3cret-token", 401},
	} {
		req := httptest.NewRequest("GET", "/", nil)
		if tc.header != "" {
			req.Header.Set("Authorization", tc.header)
		}
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != tc.status {
			t.Errorf("%q: got %d, want %d", tc.header, resp.StatusCode, tc.status)
		}
	}
}
