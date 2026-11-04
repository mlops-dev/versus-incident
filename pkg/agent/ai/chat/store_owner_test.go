package chat

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"

	"github.com/VersusControl/versus-incident/pkg/storage"
	"github.com/VersusControl/versus-incident/pkg/tenancy"
)

// The shared store must keep the exact storage path it had before owners
// existed, or every existing deployment would lose its chat history.
func TestEmptyOwnerKeepsTheOriginalNamespace(t *testing.T) {
	provider := storage.NewMemory()
	for _, org := range []string{"default", "acme"} {
		hash := sha256.Sum256([]byte(org))
		want := chatSessionBlobPrefix + hex.EncodeToString(hash[:8])
		if got := NewSessionStore(provider, tenancy.NewOrgScope(org), time.Now).blobName; got != want {
			t.Fatalf("org %q: NewSessionStore namespace %q; want the original %q", org, got, want)
		}
		if got := NewSessionStoreForOwner(provider, tenancy.NewOrgScope(org), "", time.Now).blobName; got != want {
			t.Fatalf("org %q: empty owner namespace %q; want the original %q", org, got, want)
		}
	}
}

func TestOwnersGetDistinctNamespaces(t *testing.T) {
	provider := storage.NewMemory()
	scope := tenancy.DefaultOrgScope()
	seen := map[string]string{}
	add := func(label, name string) {
		if previous, clash := seen[name]; clash {
			t.Fatalf("%s and %s share namespace %s", label, previous, name)
		}
		seen[name] = label
	}
	add("shared", NewSessionStore(provider, scope, time.Now).blobName)
	for _, owner := range []string{"iss|alice", "iss|bob", "other-iss|alice", "alice"} {
		add("owner "+owner, NewSessionStoreForOwner(provider, scope, owner, time.Now).blobName)
	}
	// An owner must not be able to name an org's shared namespace.
	add("org acme", NewSessionStore(provider, tenancy.NewOrgScope("acme"), time.Now).blobName)
	add("owner acme", NewSessionStoreForOwner(provider, scope, "acme", time.Now).blobName)
}

func TestOwnerSessionsAreInvisibleAcrossOwners(t *testing.T) {
	provider := storage.NewMemory()
	scope := tenancy.DefaultOrgScope()
	alice := NewSessionStoreForOwner(provider, scope, "iss|alice", time.Now)
	bob := NewSessionStoreForOwner(provider, scope, "iss|bob", time.Now)
	session, err := alice.Create("s-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bob.Get(session.ID); err == nil {
		t.Fatal("bob resolved alice's session id")
	}
	if list, err := bob.List(); err != nil || len(list) != 0 {
		t.Fatalf("bob lists %v (err %v); want nothing", list, err)
	}
	if err := bob.Delete(session.ID); err == nil {
		if _, getErr := alice.Get(session.ID); getErr != nil {
			t.Fatal("bob's delete removed alice's session")
		}
	}
	// Same owner, new store instance: the history is still there.
	again := NewSessionStoreForOwner(provider, scope, "iss|alice", time.Now)
	if _, err := again.Get(session.ID); err != nil {
		t.Fatalf("alice lost her session across store instances: %v", err)
	}
}
