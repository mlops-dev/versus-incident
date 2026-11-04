package controllers

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"

	chatagent "github.com/VersusControl/versus-incident/pkg/agent/ai/chat"
	"github.com/VersusControl/versus-incident/pkg/middleware"
	"github.com/VersusControl/versus-incident/pkg/storage"
	"github.com/VersusControl/versus-incident/pkg/tenancy"
)

// ownerTestHeader stands in for a verified identity: the test middleware turns
// it into a session owner, as the identity adapter does for a verified token.
const ownerTestHeader = "X-Test-Owner"

func ownerChatApp(t *testing.T, provider storage.Provider, installOwnerFactory bool) *fiber.App {
	t.Helper()
	build := func(scope tenancy.OrgScope, owner string) *chatagent.Service {
		return chatagent.NewService(chatagent.NewSessionStoreForOwner(provider, scope, owner, time.Now), apiChatRunner{}, nil, time.Now)
	}
	if installOwnerFactory {
		SetChatOwnerServiceFactory(build)
	} else {
		SetChatOwnerServiceFactory(nil)
	}
	t.Cleanup(func() { SetChatOwnerServiceFactory(nil) })

	app := fiber.New(fiber.Config{Immutable: true})
	app.Use(func(c *fiber.Ctx) error {
		middleware.MarkAuthorized(c)
		if owner := c.Get(ownerTestHeader); owner != "" {
			middleware.SetSessionOwner(c, owner)
		}
		return c.Next()
	})
	app.Use(middleware.OrgInjector())
	NewChatAdminController(func(scope tenancy.OrgScope) *chatagent.Service { return build(scope, "") }).Register(app.Group("/api"))
	return app
}

func ownerRequest(t *testing.T, app *fiber.App, method, path, owner string) (int, []byte) {
	t.Helper()
	request := httptest.NewRequest(method, path, nil)
	if owner != "" {
		request.Header.Set(ownerTestHeader, owner)
	}
	response, err := app.Test(request, -1)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	return response.StatusCode, body
}

func ownerCreate(t *testing.T, app *fiber.App, owner string) string {
	t.Helper()
	status, body := ownerRequest(t, app, "POST", "/api/admin/chat/sessions", owner)
	if status != fiber.StatusCreated {
		t.Fatalf("create as %q: status %d body %s", owner, status, body)
	}
	var session chatagent.Session
	if err := json.Unmarshal(body, &session); err != nil {
		t.Fatal(err)
	}
	return session.ID
}

func ownerListIDs(t *testing.T, app *fiber.App, path, owner string) map[string]bool {
	t.Helper()
	status, body := ownerRequest(t, app, "GET", path, owner)
	if status != fiber.StatusOK {
		t.Fatalf("list %s as %q: status %d body %s", path, owner, status, body)
	}
	var decoded any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	collectIDs(decoded, ids)
	return ids
}

// collectIDs gathers every "id" value in a decoded response, so the check does
// not depend on how a list endpoint wraps its sessions.
func collectIDs(value any, ids map[string]bool) {
	switch v := value.(type) {
	case map[string]any:
		if id, ok := v["id"].(string); ok {
			ids[id] = true
		}
		for _, child := range v {
			collectIDs(child, ids)
		}
	case []any:
		for _, child := range v {
			collectIDs(child, ids)
		}
	}
}

// Each identified user sees only their own sessions, on both API versions, and
// cannot read or delete another user's session by id.
func TestChatSessionsAreSeparatedByOwner(t *testing.T) {
	app := ownerChatApp(t, storage.NewMemory(), true)
	alice := ownerCreate(t, app, "iss|alice")
	bob := ownerCreate(t, app, "iss|bob")
	shared := ownerCreate(t, app, "")

	for _, list := range []string{"/api/admin/chat/sessions", "/api/v1/agent/sessions"} {
		for owner, want := range map[string]string{"iss|alice": alice, "iss|bob": bob, "": shared} {
			ids := ownerListIDs(t, app, list, owner)
			if !ids[want] || len(ids) != 1 {
				t.Errorf("%s as %q lists %v; want only %s", list, owner, ids, want)
			}
		}
	}

	for _, path := range []string{"/api/admin/chat/sessions/" + alice, "/api/v1/agent/sessions/" + alice} {
		if status, _ := ownerRequest(t, app, "GET", path, "iss|alice"); status != fiber.StatusOK {
			t.Errorf("owner cannot read their own session at %s: %d", path, status)
		}
		for _, other := range []string{"iss|bob", ""} {
			if status, body := ownerRequest(t, app, "GET", path, other); status == fiber.StatusOK {
				t.Errorf("%q read alice's session at %s: %s", other, path, body)
			}
		}
	}

	if status, _ := ownerRequest(t, app, "DELETE", "/api/admin/chat/sessions/"+alice, "iss|bob"); status == fiber.StatusOK || status == fiber.StatusNoContent {
		t.Fatal("another owner deleted alice's session")
	}
	if status, _ := ownerRequest(t, app, "GET", "/api/admin/chat/sessions/"+alice, "iss|alice"); status != fiber.StatusOK {
		t.Fatal("alice's session is gone after another owner's delete attempt")
	}
}

// An identified caller must never fall back to the shared sessions, even when
// the owner factory is missing.
func TestOwnerWithoutOwnerFactoryIsUnavailableNotShared(t *testing.T) {
	app := ownerChatApp(t, storage.NewMemory(), false)
	shared := ownerCreate(t, app, "")
	status, body := ownerRequest(t, app, "GET", "/api/admin/chat/sessions", "iss|alice")
	if status != fiber.StatusServiceUnavailable {
		t.Fatalf("status %d body %s; want 503 rather than the shared sessions", status, body)
	}
	if status, _ := ownerRequest(t, app, "GET", "/api/admin/chat/sessions/"+shared, "iss|alice"); status == fiber.StatusOK {
		t.Fatal("an identified caller read a shared session")
	}
}

// Callers without an owner, the gateway-secret path, keep the sessions they had
// before owners existed.
func TestSharedSessionsSurviveTheOwnerChange(t *testing.T) {
	provider := storage.NewMemory()
	before := chatagent.NewService(chatagent.NewSessionStore(provider, tenancy.DefaultOrgScope(), time.Now), apiChatRunner{}, nil, time.Now)
	session, err := before.Create()
	if err != nil {
		t.Fatal(err)
	}
	app := ownerChatApp(t, provider, true)
	if ids := ownerListIDs(t, app, "/api/admin/chat/sessions", ""); !ids[session.ID] {
		t.Fatalf("a session created before owners existed is gone for shared callers: %v", ids)
	}
	if ids := ownerListIDs(t, app, "/api/admin/chat/sessions", "iss|alice"); ids[session.ID] {
		t.Fatal("an identified user sees the shared sessions")
	}
}
