package middleware

import (
	"testing"

	"github.com/gofiber/fiber/v2"
)

// The binary starts without a gateway secret only when this reports true, so
// it must follow registration and clearing exactly.
func TestAuthMiddlewareRegistered(t *testing.T) {
	t.Cleanup(func() { SetAuthMiddleware(nil) })
	SetAuthMiddleware(nil)
	if AuthMiddlewareRegistered() {
		t.Fatal("reported registered with no handler")
	}
	SetAuthMiddleware(func(c *fiber.Ctx) error { return c.Next() })
	if !AuthMiddlewareRegistered() {
		t.Fatal("a registered handler is not reported")
	}
	SetAuthMiddleware(nil)
	if AuthMiddlewareRegistered() {
		t.Fatal("still reported after clearing")
	}
}
