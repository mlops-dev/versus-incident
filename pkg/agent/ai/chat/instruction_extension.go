package chat

import (
	"strings"
	"sync/atomic"
)

type instructionPrefixProvider func() string

var instructionPrefix atomic.Pointer[instructionPrefixProvider]

// SetInstructionPrefix installs a provider of text placed before the base system
// prompt on every chat turn, so an external module can set the agent's voice
// without editing the embedded prompt. The base prompt, including its rules,
// still comes last and intact. A nil provider removes the prefix.
func SetInstructionPrefix(provider func() string) {
	if provider == nil {
		instructionPrefix.Store(nil)
		return
	}
	p := instructionPrefixProvider(provider)
	instructionPrefix.Store(&p)
}

// Instruction returns the system prompt used for a chat run: the base prompt,
// preceded by the installed prefix when it is not blank. With no prefix it is
// exactly SystemPrompt.
func Instruction() string {
	provider := instructionPrefix.Load()
	if provider == nil {
		return SystemPrompt()
	}
	prefix := strings.TrimSpace((*provider)())
	if prefix == "" {
		return SystemPrompt()
	}
	return prefix + "\n\n" + SystemPrompt()
}
