// Package auth identifies users from an OpenID Connect ID token forwarded by
// an authenticating proxy in front of the app, such as oauth2-proxy. The proxy
// runs the login flow; this package only verifies the token it forwards. The
// signature is checked against the identity provider's published keys, along
// with issuer, audience and expiry, so a header set by anything other than the
// identity provider is rejected.
//
// A verified user is let past the shared gateway secret with the same
// permissions a gateway-secret user has, is recorded as the requester, and
// gets a private set of chat sessions. Per-user authorization is deliberately
// absent: identity separates history and attributes actions, it does not
// change what a user may do.
//
// A request without a valid token is passed on unchanged, so the gateway
// secret keeps working as the way in when the identity provider is down.
package auth

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/gofiber/fiber/v2"

	"github.com/VersusControl/versus-incident/pkg/core"
	"github.com/VersusControl/versus-incident/pkg/middleware"
	sreextconfig "github.com/VersusControl/versus-incident/pkg/sreext/config"
)

// The auth handler is read once when the routes are mounted, so it has to be
// registered at package initialization. Discovery is deferred to the first
// request carrying a token: the app starts even while the identity provider is
// unreachable, and serves gateway-secret users in the meantime.
func init() {
	root, err := sreextconfig.Load()
	if err != nil {
		log.Printf("sreext auth: settings not loaded, user sign-in is off: %v", err)
		return
	}
	if !root.Auth.Enable {
		return
	}
	middleware.SetAuthMiddleware(New(root.Auth, nil).Handler)
	log.Printf("sreext auth: verifying ID tokens from %s for client %s", root.Auth.IssuerURL, root.Auth.ClientID)
}

const (
	// discoveryTimeout bounds one fetch of the issuer's discovery document.
	discoveryTimeout = 10 * time.Second
	// discoveryRetry spaces retries after a failed discovery, so an
	// unreachable identity provider is not contacted on every request.
	discoveryRetry = 30 * time.Second
)

// errDiscoveryPending reports that a recent discovery failed and the retry
// interval has not passed yet.
var errDiscoveryPending = errors.New("identity provider discovery failed recently")

// Authenticator verifies forwarded ID tokens for one issuer and client.
type Authenticator struct {
	cfg    sreextconfig.AuthConfig
	client *http.Client
	now    func() time.Time

	mu          sync.Mutex
	verifier    *oidc.IDTokenVerifier
	lastFailure time.Time
}

// New returns an authenticator for cfg. A nil client selects a client with a
// bounded timeout; tests supply one that reaches a local identity provider.
func New(cfg sreextconfig.AuthConfig, client *http.Client) *Authenticator {
	if client == nil {
		client = &http.Client{Timeout: discoveryTimeout}
	}
	return &Authenticator{cfg: cfg, client: client, now: time.Now}
}

// verifierFor returns the token verifier, running discovery on first use. A
// failure is retried no sooner than discoveryRetry, and the cause is logged
// once per attempt rather than on every request.
func (a *Authenticator) verifierFor() (*oidc.IDTokenVerifier, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.verifier != nil {
		return a.verifier, nil
	}
	if !a.lastFailure.IsZero() && a.now().Sub(a.lastFailure) < discoveryRetry {
		return nil, errDiscoveryPending
	}
	// The context carries the HTTP client for the later signing-key fetches
	// as well; go-oidc keeps only the client from it, not its deadline.
	ctx := oidc.ClientContext(context.Background(), a.client)
	provider, err := oidc.NewProvider(ctx, a.cfg.IssuerURL)
	if err != nil {
		a.lastFailure = a.now()
		log.Printf("sreext auth: identity provider discovery failed, retrying in %s: %v", discoveryRetry, err)
		return nil, err
	}
	a.verifier = provider.Verifier(&oidc.Config{ClientID: a.cfg.ClientID, Now: a.now})
	return a.verifier, nil
}

// Identity is what a verified token establishes about the caller.
type Identity struct {
	// Owner is the stable key of the user's private data: issuer and subject,
	// which do not change when a display name or email address does.
	Owner string
	// Actor is the name recorded as the requester.
	Actor string
}

// Verify checks a raw ID token and returns the identity it establishes.
func (a *Authenticator) Verify(ctx context.Context, raw string) (Identity, error) {
	verifier, err := a.verifierFor()
	if err != nil {
		return Identity{}, err
	}
	token, err := verifier.Verify(ctx, raw)
	if err != nil {
		return Identity{}, err
	}
	// The subject keys the user's private data; without it every such token
	// would share one owner.
	if strings.TrimSpace(token.Subject) == "" {
		return Identity{}, errors.New("token has no subject")
	}
	var claims map[string]any
	if err := token.Claims(&claims); err != nil {
		return Identity{}, fmt.Errorf("decode token claims: %w", err)
	}
	if len(a.cfg.AllowedGroups) > 0 && !memberOfAny(claims[a.cfg.GroupsClaim], a.cfg.AllowedGroups) {
		return Identity{}, errors.New("token holds none of the allowed groups")
	}
	actor := ""
	for _, name := range a.cfg.IdentityClaims {
		if value, ok := claims[name].(string); ok && strings.TrimSpace(value) != "" {
			actor = strings.TrimSpace(value)
			break
		}
	}
	if actor == "" {
		actor = token.Subject
	}
	return Identity{Owner: token.Issuer + "|" + token.Subject, Actor: actor}, nil
}

// Handler is the Fiber middleware. It only ever adds trust: a request it cannot
// verify continues unchanged and is judged by the gateway-secret guard.
func (a *Authenticator) Handler(c *fiber.Ctx) error {
	raw := bearerToken(c.Get(a.cfg.TokenHeader))
	if raw == "" {
		return c.Next()
	}
	identity, err := a.Verify(c.UserContext(), raw)
	if err != nil {
		return c.Next()
	}
	// The proxy attaches the token to any request carrying its session
	// cookie, so a page on another site could make the browser send a
	// state-changing request that arrives fully authenticated. Browsers
	// label such requests; refuse them.
	if !safeMethod(c.Method()) && crossSite(c.Get("Sec-Fetch-Site")) {
		return c.Status(fiber.StatusForbidden).JSON(fiber.Map{"error": "invalid request origin"})
	}
	middleware.MarkAuthorized(c)
	middleware.SetRequestActor(c, identity.Actor)
	middleware.SetSessionOwner(c, identity.Owner)
	// The gateway guard grants the community permissions only on its own
	// path, and is skipped for a request marked authorized, so the same set
	// is granted here: how a user signed in must not change what they may do.
	for _, permission := range core.CommunityPermissions() {
		middleware.SetRequestPermission(c, string(permission), true)
	}
	return c.Next()
}

// bearerToken extracts the token from a header value, accepting both a bare
// token and an RFC 6750 "Bearer <token>" value, whatever the header.
func bearerToken(value string) string {
	value = strings.TrimSpace(value)
	if strings.EqualFold(value, "bearer") {
		return ""
	}
	if len(value) > len("bearer ") && strings.EqualFold(value[:len("bearer ")], "bearer ") {
		value = strings.TrimSpace(value[len("bearer "):])
	}
	if strings.ContainsAny(value, " \t") {
		return ""
	}
	return value
}

func safeMethod(method string) bool {
	return method == fiber.MethodGet || method == fiber.MethodHead || method == fiber.MethodOptions
}

// crossSite reports a Sec-Fetch-Site value that marks a request as started by
// another origin. A missing value means a client that is not a browser, which
// cannot be made to send a request on a user's behalf by a web page.
func crossSite(secFetchSite string) bool {
	switch strings.ToLower(strings.TrimSpace(secFetchSite)) {
	case "", "same-origin", "none":
		return false
	default:
		return true
	}
}

// memberOfAny reports whether a groups claim, a list of strings or a single
// string, contains one of the allowed groups.
func memberOfAny(claim any, allowed []string) bool {
	var groups []string
	switch value := claim.(type) {
	case string:
		groups = []string{value}
	case []any:
		for _, item := range value {
			if group, ok := item.(string); ok {
				groups = append(groups, group)
			}
		}
	}
	for _, group := range groups {
		for _, want := range allowed {
			if group == want {
				return true
			}
		}
	}
	return false
}
