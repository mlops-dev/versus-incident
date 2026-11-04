package e2e

import (
	"testing"

	"github.com/VersusControl/versus-incident/pkg/tenancy"
)

// The binary installs ChatServiceForOwner for signed-in users. Built through
// the real agent construction, it must give each owner a private history and
// leave the shared history to callers without one.
func TestBuiltChatServiceSeparatesOwners(t *testing.T) {
	scope := tenancy.NewOrgScope("acme")
	bundle := buildBundle(scope)
	if bundle.ChatService == nil || bundle.ChatServiceForOwner == nil {
		t.Fatal("chat service factories are not built")
	}
	alice := bundle.ChatServiceForOwner(scope, "iss|alice")
	bob := bundle.ChatServiceForOwner(scope, "iss|bob")
	shared := bundle.ChatService(scope)
	for name, service := range map[string]any{"alice": alice, "bob": bob, "shared": shared} {
		if service == nil {
			t.Fatalf("%s service is nil", name)
		}
	}
	session, err := alice.Create()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bob.Get(session.ID); err == nil {
		t.Fatal("bob resolved alice's session")
	}
	if _, err := shared.Get(session.ID); err == nil {
		t.Fatal("the shared service resolved alice's session")
	}
	if _, err := bundle.ChatServiceForOwner(scope, "iss|alice").Get(session.ID); err != nil {
		t.Fatalf("alice cannot read her own session from a new service: %v", err)
	}
	// The factory keeps the boot-scope rule: another org gets no service.
	if bundle.ChatServiceForOwner(tenancy.NewOrgScope("other"), "iss|alice") != nil {
		t.Fatal("an owner service was built for an org the agent was not built for")
	}
}
