package auth

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/gofiber/fiber/v2"

	"github.com/VersusControl/versus-incident/pkg/core"
	"github.com/VersusControl/versus-incident/pkg/middleware"
	sreextconfig "github.com/VersusControl/versus-incident/pkg/sreext/config"
)

const clientID = "heobot"

// issuer is a minimal OpenID provider: a discovery document and a key set,
// plus a key to sign tokens with.
type issuer struct {
	srv       *httptest.Server
	key       *rsa.PrivateKey
	discovery atomic.Int32
	down      atomic.Bool
}

func newIssuer(t *testing.T) *issuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	iss := &issuer{key: key}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		iss.discovery.Add(1)
		if iss.down.Load() {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                iss.srv.URL,
			"authorization_endpoint":                iss.srv.URL + "/auth",
			"token_endpoint":                        iss.srv.URL + "/token",
			"jwks_uri":                              iss.srv.URL + "/keys",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}}})
	})
	iss.srv = httptest.NewServer(mux)
	t.Cleanup(iss.srv.Close)
	return iss
}

func (iss *issuer) config() sreextconfig.AuthConfig {
	return sreextconfig.AuthConfig{
		Enable: true, IssuerURL: iss.srv.URL, ClientID: clientID,
		TokenHeader: "Authorization", IdentityClaims: []string{"email", "preferred_username", "sub"}, GroupsClaim: "groups",
	}
}

// claims returns a valid claim set for subject sub; callers override fields.
func (iss *issuer) claims(sub string) map[string]any {
	now := time.Now()
	return map[string]any{
		"iss": iss.srv.URL, "aud": clientID, "sub": sub,
		"iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(),
		"email": sub + "@example.com",
	}
}

func sign(t *testing.T, key *rsa.PrivateKey, keyID string, claims map[string]any) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: key, KeyID: keyID}}, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(claims)
	object, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := object.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func (iss *issuer) token(t *testing.T, claims map[string]any) string {
	return sign(t, iss.key, "k1", claims)
}

// observed is what the request looked like after the handler ran.
type observed struct {
	Status      int
	Authorized  bool
	Actor       string
	Owner       string
	Permissions map[string]bool
}

func run(t *testing.T, a *Authenticator, method, header, value string, extra map[string]string) observed {
	t.Helper()
	app := fiber.New()
	var seen observed
	app.Use(a.Handler)
	app.All("/x", func(c *fiber.Ctx) error {
		seen.Authorized = middleware.RequestAuthorized(c)
		seen.Actor = middleware.RequestActor(c)
		seen.Owner = middleware.SessionOwner(c)
		seen.Permissions = map[string]bool{}
		for _, permission := range core.CommunityPermissions() {
			if allowed, explicit := middleware.RequestPermission(c, string(permission)); explicit {
				seen.Permissions[string(permission)] = allowed
			}
		}
		return c.SendStatus(fiber.StatusOK)
	})
	request := httptest.NewRequest(method, "/x", nil)
	if header != "" {
		request.Header.Set(header, value)
	}
	for k, v := range extra {
		request.Header.Set(k, v)
	}
	response, err := app.Test(request, -1)
	if err != nil {
		t.Fatal(err)
	}
	seen.Status = response.StatusCode
	return seen
}

func newAuthenticator(iss *issuer, cfg sreextconfig.AuthConfig) *Authenticator {
	return New(cfg, iss.srv.Client())
}

func TestValidTokenAuthorizesWithIdentityAndCommunityPermissions(t *testing.T) {
	iss := newIssuer(t)
	a := newAuthenticator(iss, iss.config())
	got := run(t, a, "GET", "Authorization", "Bearer "+iss.token(t, iss.claims("alice")), nil)
	if got.Status != 200 || !got.Authorized {
		t.Fatalf("got %+v; want authorized", got)
	}
	if got.Actor != "alice@example.com" {
		t.Errorf("actor = %q; want the email claim", got.Actor)
	}
	if got.Owner != iss.srv.URL+"|alice" {
		t.Errorf("owner = %q; want issuer|subject", got.Owner)
	}
	for _, permission := range core.CommunityPermissions() {
		if !got.Permissions[string(permission)] {
			t.Errorf("permission %s not granted; a signed-in user must match a gateway-secret user", permission)
		}
	}
	if len(got.Permissions) != len(core.CommunityPermissions()) {
		t.Errorf("granted %v; want exactly the community set", got.Permissions)
	}
}

// Every way a token can be wrong must leave the request unauthenticated, so the
// gateway guard decides. None of them may grant anything.
func TestInvalidTokensAreNotTrusted(t *testing.T) {
	iss := newIssuer(t)
	a := newAuthenticator(iss, iss.config())
	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	with := func(change func(map[string]any)) string {
		claims := iss.claims("mallory")
		change(claims)
		return iss.token(t, claims)
	}
	cases := map[string]string{
		"expired":          with(func(c map[string]any) { c["exp"] = time.Now().Add(-time.Minute).Unix() }),
		"wrong audience":   with(func(c map[string]any) { c["aud"] = "another-client" }),
		"wrong issuer":     with(func(c map[string]any) { c["iss"] = "https://evil.example" }),
		"no subject":       with(func(c map[string]any) { delete(c, "sub") }),
		"foreign key":      sign(t, otherKey, "k1", iss.claims("mallory")),
		"unknown key id":   sign(t, otherKey, "k-unknown", iss.claims("mallory")),
		"garbage":          "not.a.jwt",
		"unsigned":         "eyJhbGciOiJub25lIn0." + "eyJzdWIiOiJtYWxsb3J5In0.",
		"tampered payload": tamper(iss.token(t, iss.claims("mallory"))),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			got := run(t, a, "GET", "Authorization", "Bearer "+raw, nil)
			if got.Status != 200 || got.Authorized || got.Actor != "" || got.Owner != "" || len(got.Permissions) != 0 {
				t.Fatalf("got %+v; an invalid token must pass through unauthenticated", got)
			}
		})
	}
}

// tamper swaps the payload of a signed token for another one, keeping the
// original signature.
func tamper(raw string) string {
	parts := strings.Split(raw, ".")
	parts[1] = "eyJzdWIiOiJhZG1pbiIsImF1ZCI6Imhlb2JvdCJ9"
	return strings.Join(parts, ".")
}

func TestNoTokenPassesThroughUnchanged(t *testing.T) {
	iss := newIssuer(t)
	a := newAuthenticator(iss, iss.config())
	for _, value := range []string{"", "Bearer", "Bearer ", basicAuth("user", "pass"), "Bearer two words"} {
		got := run(t, a, "POST", "Authorization", value, map[string]string{"Sec-Fetch-Site": "cross-site"})
		if got.Status != 200 || got.Authorized {
			t.Fatalf("value %q: got %+v; want an untouched request", value, got)
		}
	}
	if iss.discovery.Load() != 0 {
		t.Fatal("discovery ran although no token was presented")
	}
}

func TestTokenHeaderForms(t *testing.T) {
	iss := newIssuer(t)
	raw := iss.token(t, iss.claims("alice"))
	for _, value := range []string{"Bearer " + raw, "bearer " + raw, "BEARER  " + raw, " Bearer " + raw + " "} {
		if got := run(t, newAuthenticator(iss, iss.config()), "GET", "Authorization", value, nil); !got.Authorized {
			t.Errorf("Authorization %q was not accepted", value[:12])
		}
	}
	cfg := iss.config()
	cfg.TokenHeader = "X-Forwarded-Id-Token"
	a := newAuthenticator(iss, cfg)
	if got := run(t, a, "GET", "X-Forwarded-Id-Token", raw, nil); !got.Authorized {
		t.Error("a bare token in a custom header was not accepted")
	}
	if got := run(t, a, "GET", "Authorization", "Bearer "+raw, nil); got.Authorized {
		t.Error("a token in a header other than the configured one was trusted")
	}
}

func TestActorFallsBackThroughIdentityClaims(t *testing.T) {
	iss := newIssuer(t)
	a := newAuthenticator(iss, iss.config())
	claims := iss.claims("u-1")
	delete(claims, "email")
	claims["preferred_username"] = "bob"
	if got := run(t, a, "GET", "Authorization", "Bearer "+iss.token(t, claims), nil); got.Actor != "bob" {
		t.Errorf("actor = %q; want preferred_username when email is absent", got.Actor)
	}
	delete(claims, "preferred_username")
	claims["email"] = "   "
	if got := run(t, a, "GET", "Authorization", "Bearer "+iss.token(t, claims), nil); got.Actor != "u-1" {
		t.Errorf("actor = %q; want the subject when no other claim has a value", got.Actor)
	}
	claims["email"] = 42 // a non-string claim is skipped, not printed
	if got := run(t, a, "GET", "Authorization", "Bearer "+iss.token(t, claims), nil); got.Actor != "u-1" {
		t.Errorf("actor = %q; a non-string claim must be skipped", got.Actor)
	}
}

// The owner keys a user's chat history, so it must survive a change of email.
func TestOwnerIsStableAcrossDisplayChanges(t *testing.T) {
	iss := newIssuer(t)
	a := newAuthenticator(iss, iss.config())
	before := iss.claims("u-1")
	after := iss.claims("u-1")
	after["email"] = "renamed@example.com"
	first := run(t, a, "GET", "Authorization", "Bearer "+iss.token(t, before), nil)
	second := run(t, a, "GET", "Authorization", "Bearer "+iss.token(t, after), nil)
	if first.Owner == "" || first.Owner != second.Owner {
		t.Fatalf("owner changed with the email: %q vs %q", first.Owner, second.Owner)
	}
	if first.Actor == second.Actor {
		t.Fatal("the recorded actor should follow the current email")
	}
	other := run(t, a, "GET", "Authorization", "Bearer "+iss.token(t, iss.claims("u-2")), nil)
	if other.Owner == first.Owner {
		t.Fatal("two subjects share an owner")
	}
}

func TestAllowedGroups(t *testing.T) {
	iss := newIssuer(t)
	cfg := iss.config()
	cfg.AllowedGroups = []string{"sre", "mlops"}
	a := newAuthenticator(iss, cfg)
	cases := []struct {
		name   string
		groups any
		want   bool
	}{
		{"member of one", []string{"dev", "mlops"}, true},
		{"single string claim", "sre", true},
		{"not a member", []string{"dev"}, false},
		{"empty list", []string{}, false},
		{"claim missing", nil, false},
		{"wrong type", 7, false},
		{"case differs", []string{"SRE"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			claims := iss.claims("u")
			if tc.groups != nil {
				claims["groups"] = tc.groups
			}
			if got := run(t, a, "GET", "Authorization", "Bearer "+iss.token(t, claims), nil); got.Authorized != tc.want {
				t.Fatalf("authorized = %v; want %v", got.Authorized, tc.want)
			}
		})
	}
}

// The proxy adds the token to any request carrying its cookie, so a browser
// request started by another site must not be able to change anything.
func TestStateChangingRequestsFromOtherSitesAreRefused(t *testing.T) {
	iss := newIssuer(t)
	a := newAuthenticator(iss, iss.config())
	bearer := "Bearer " + iss.token(t, iss.claims("alice"))
	cases := []struct {
		method, site string
		wantStatus   int
		wantAuth     bool
	}{
		{"POST", "cross-site", 403, false},
		{"DELETE", "same-site", 403, false},
		{"PUT", "Cross-Site", 403, false},
		{"POST", "same-origin", 200, true},
		{"POST", "none", 200, true},
		{"POST", "", 200, true}, // not a browser
		{"GET", "cross-site", 200, true},
		{"HEAD", "cross-site", 200, true},
	}
	for _, tc := range cases {
		extra := map[string]string{}
		if tc.site != "" {
			extra["Sec-Fetch-Site"] = tc.site
		}
		got := run(t, a, tc.method, "Authorization", bearer, extra)
		if got.Status != tc.wantStatus || got.Authorized != tc.wantAuth {
			t.Errorf("%s with Sec-Fetch-Site %q: status %d authorized %v; want %d %v", tc.method, tc.site, got.Status, got.Authorized, tc.wantStatus, tc.wantAuth)
		}
	}
}

func TestDiscoveryRunsOnceAndIsCached(t *testing.T) {
	iss := newIssuer(t)
	a := newAuthenticator(iss, iss.config())
	for i := 0; i < 5; i++ {
		if got := run(t, a, "GET", "Authorization", "Bearer "+iss.token(t, iss.claims("alice")), nil); !got.Authorized {
			t.Fatalf("request %d not authorized", i)
		}
	}
	if n := iss.discovery.Load(); n != 1 {
		t.Fatalf("discovery ran %d times; want once", n)
	}
}

// While the identity provider is down, tokens cannot be checked, so nothing is
// trusted; the provider is not hammered, and sign-in recovers on its own.
func TestDiscoveryFailureFailsClosedAndRetriesLater(t *testing.T) {
	iss := newIssuer(t)
	iss.down.Store(true)
	a := newAuthenticator(iss, iss.config())
	clock := time.Now()
	a.now = func() time.Time { return clock }
	bearer := "Bearer " + iss.token(t, iss.claims("alice"))

	for i := 0; i < 3; i++ {
		if got := run(t, a, "GET", "Authorization", bearer, nil); got.Authorized {
			t.Fatal("a token was trusted although its issuer could not be reached")
		}
	}
	if n := iss.discovery.Load(); n != 1 {
		t.Fatalf("discovery ran %d times within the retry interval; want once", n)
	}

	iss.down.Store(false)
	clock = clock.Add(discoveryRetry + time.Second)
	// Re-sign so the token is valid at the advanced clock.
	claims := iss.claims("alice")
	claims["iat"], claims["exp"] = clock.Unix(), clock.Add(5*time.Minute).Unix()
	if got := run(t, a, "GET", "Authorization", "Bearer "+iss.token(t, claims), nil); !got.Authorized {
		t.Fatal("sign-in did not recover after the identity provider came back")
	}
}

func TestBearerToken(t *testing.T) {
	cases := map[string]string{
		"":                    "",
		"abc":                 "abc",
		"Bearer abc":          "abc",
		"bearer   abc  ":      "abc",
		"Bearer":              "",
		"Bearer a b":          "",
		basicAuth("user", ""): "",
		"a\tb":                "",
		"  plain.jwt.x  ":     "plain.jwt.x",
	}
	for in, want := range cases {
		if got := bearerToken(in); got != want {
			t.Errorf("bearerToken(%q) = %q; want %q", in, got, want)
		}
	}
}

// basicAuth builds an RFC 7617 header value at runtime. The tests only need a
// value of that shape; spelling it out as a literal makes it look like a leaked
// credential to secret scanners.
func basicAuth(user, password string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
}
