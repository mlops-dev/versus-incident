package persona

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/VersusControl/versus-incident/pkg/agent/ai/chat"
	sreextconfig "github.com/VersusControl/versus-incident/pkg/sreext/config"
)

func stubConfig(t *testing.T, root sreextconfig.Root, err error) {
	t.Helper()
	previous := loadConfig
	loadConfig = func() (sreextconfig.Root, error) { return root, err }
	t.Cleanup(func() { loadConfig = previous })
}

func enabled(prompt string) sreextconfig.PersonaConfig {
	return sreextconfig.PersonaConfig{Enable: true, Prompt: prompt}
}

func TestCompose(t *testing.T) {
	for _, blank := range []string{"", "   ", "\n\t\n"} {
		if got := Compose(enabled(blank)); got != "" {
			t.Errorf("Compose(%q) = %q; want nothing for a blank prompt", blank, got)
		}
	}
	got := Compose(enabled("  반말로 짧게 답한다  \n"))
	if !strings.HasPrefix(got, notice) {
		t.Fatal("the fixed notice must come first")
	}
	if !strings.HasSuffix(got, "\n\n반말로 짧게 답한다") {
		t.Fatalf("operator text must follow the notice, trimmed: %q", got)
	}
}

func TestComposeDisabledIgnoresText(t *testing.T) {
	cfg := sreextconfig.PersonaConfig{Enable: false, Prompt: "VOICE", Text: "VOICE"}
	if got := Compose(cfg); got != "" {
		t.Fatalf("a disabled persona produced %q", got)
	}
}

func TestComposeUsesFileTextWhenNoInlinePrompt(t *testing.T) {
	got := Compose(sreextconfig.PersonaConfig{Enable: true, Text: "FROM-FILE"})
	if !strings.HasSuffix(got, "FROM-FILE") {
		t.Fatalf("file text not used: %q", got)
	}
}

func TestComposeInlinePromptWinsOverFileText(t *testing.T) {
	got := Compose(sreextconfig.PersonaConfig{Enable: true, Prompt: "INLINE", Text: "FROM-FILE"})
	if !strings.HasSuffix(got, "INLINE") || strings.Contains(got, "FROM-FILE") {
		t.Fatalf("inline prompt must win: %q", got)
	}
}

// The notice is what keeps a persona from displacing evidence; it must say so.
func TestNoticeStatesTheBoundaries(t *testing.T) {
	for _, phrase := range []string{"tone", "tool results", "Never reuse the facts", "outage"} {
		if !strings.Contains(notice, phrase) {
			t.Errorf("notice does not mention %q", phrase)
		}
	}
}

// Importing the package installs the prefix, and it reaches the real chat
// system prompt ahead of the agent's own rules.
func TestPersonaReachesTheChatInstruction(t *testing.T) {
	stubConfig(t, sreextconfig.Root{Persona: enabled("VOICE-MARKER")}, nil)
	got := chat.Instruction()
	marker := strings.Index(got, "VOICE-MARKER")
	if marker < 0 {
		t.Fatal("the persona text is missing from the chat instruction")
	}
	base := strings.Index(got, chat.SystemPrompt())
	if base < 0 || marker > base {
		t.Fatal("the persona must come before the agent's own prompt")
	}
	if !strings.HasSuffix(got, chat.SystemPrompt()) {
		t.Fatal("the agent's own prompt must be last and unmodified")
	}
}

func TestNoPersonaLeavesTheChatInstructionUnchanged(t *testing.T) {
	stubConfig(t, sreextconfig.Root{}, nil)
	if chat.Instruction() != chat.SystemPrompt() {
		t.Fatal("an empty persona changed the chat instruction")
	}
}

// A broken settings file must not break a chat turn.
func TestConfigErrorMeansNoPersonaNotAFailure(t *testing.T) {
	stubConfig(t, sreextconfig.Root{Persona: enabled("VOICE-MARKER")}, errors.New("sreext config: broken"))
	if chat.Instruction() != chat.SystemPrompt() {
		t.Fatal("a configuration error changed the chat instruction")
	}
}

func TestPersonaIsAppliedToChatOnly(t *testing.T) {
	stubConfig(t, sreextconfig.Root{Persona: enabled("VOICE-MARKER")}, nil)
	if strings.Contains(chat.SystemPrompt(), "VOICE-MARKER") {
		t.Fatal("SystemPrompt() must stay the unmodified base prompt")
	}
}

// The shipped persona is on by default, so it is part of every chat turn. It
// must stay small, speak as someone who investigates and explains rather than
// one who approves or orders work, and keep the shape the agent relies on.
func TestShippedPersona(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "config", "persona", "heobot.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if len(raw) > 8<<10 {
		t.Fatalf("shipped persona is %d bytes; keep it under 8 KiB", len(raw))
	}
	for _, must := range []string{"허봇", "반말", "결론", "확인 안 한", "장애"} {
		if !strings.Contains(text, must) {
			t.Errorf("shipped persona does not cover %q", must)
		}
	}
	// The bot reads and explains. Wording that approves or orders an action
	// would contradict the read-only agent and is allowed only where the
	// persona lists it as something not to say.
	for _, order := range []string{"해도 돼", "배포해", "싱크해줘"} {
		for _, line := range strings.Split(text, "\n") {
			if strings.Contains(line, order) && !strings.Contains(line, "하지 않는다") {
				t.Errorf("line %q uses the approving phrase %q outside the list of things not to say", line, order)
			}
		}
	}
}
