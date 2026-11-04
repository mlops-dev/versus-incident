package chat

import (
	"strings"
	"sync"
	"testing"
)

func resetInstructionPrefix(t *testing.T) {
	t.Helper()
	t.Cleanup(func() { SetInstructionPrefix(nil) })
	SetInstructionPrefix(nil)
}

// With nothing installed the chat agent must behave exactly as it did before the
// hook existed.
func TestInstructionWithoutPrefixIsTheBasePromptUnchanged(t *testing.T) {
	resetInstructionPrefix(t)
	if Instruction() != SystemPrompt() {
		t.Fatal("Instruction() differs from SystemPrompt() with no prefix installed")
	}
}

func TestInstructionPutsThePrefixBeforeTheIntactBasePrompt(t *testing.T) {
	resetInstructionPrefix(t)
	SetInstructionPrefix(func() string { return "PERSONA-TEXT" })
	got := Instruction()
	if !strings.HasPrefix(got, "PERSONA-TEXT\n\n") {
		t.Fatalf("prefix is not first: %.60q", got)
	}
	if !strings.HasSuffix(got, SystemPrompt()) {
		t.Fatal("the base prompt, with its rules, must come last and unmodified")
	}
}

func TestInstructionIgnoresABlankPrefix(t *testing.T) {
	resetInstructionPrefix(t)
	for _, blank := range []string{"", "   ", "\n\t \n"} {
		SetInstructionPrefix(func() string { return blank })
		if Instruction() != SystemPrompt() {
			t.Fatalf("a blank prefix %q changed the prompt", blank)
		}
	}
}

func TestInstructionPrefixCanBeRemoved(t *testing.T) {
	resetInstructionPrefix(t)
	SetInstructionPrefix(func() string { return "X" })
	SetInstructionPrefix(nil)
	if Instruction() != SystemPrompt() {
		t.Fatal("removing the prefix did not restore the base prompt")
	}
}

// The provider is consulted on every turn, so a change takes effect without a
// rebuild of the agent.
func TestInstructionConsultsTheProviderEachTime(t *testing.T) {
	resetInstructionPrefix(t)
	text := "first"
	SetInstructionPrefix(func() string { return text })
	if !strings.HasPrefix(Instruction(), "first") {
		t.Fatal("first value not used")
	}
	text = "second"
	if !strings.HasPrefix(Instruction(), "second") {
		t.Fatal("the provider is not consulted on each call")
	}
}

func TestInstructionIsSafeForConcurrentUse(t *testing.T) {
	resetInstructionPrefix(t)
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); SetInstructionPrefix(func() string { return "p" }) }()
		go func() { defer wg.Done(); _ = Instruction() }()
	}
	wg.Wait()
}
