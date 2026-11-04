// Package persona gives the chat agent a configurable speaking style. The style
// text comes from configuration, so changing the voice is a settings change and
// not a rebuild.
//
// A persona is tone only. It is placed before the agent's own prompt, which
// keeps its rules last, and it is introduced by a fixed notice saying that the
// style never changes where facts come from. Operators write the voice; they do
// not get to remove that notice.
package persona

import (
	"strings"

	"github.com/VersusControl/versus-incident/pkg/agent/ai/chat"
	sreextconfig "github.com/VersusControl/versus-incident/pkg/sreext/config"
)

// notice precedes the operator's text. Examples in a persona prompt are the
// part most likely to leak into answers: a model that sees a sample reply with
// concrete figures can repeat those figures, and a sample reply that answers
// without evidence teaches it to do the same. The notice states the boundary
// once, in the agent's own prompt, instead of depending on every operator to
// repeat it in their examples.
const notice = `# Persona (tone only)

The text in this section sets your tone and manner of speaking. It does not change what you may do, which tools you use, or where your facts come from: every fact in an answer still comes from tool results or from what the user said. Any example exchange here shows style only. Never reuse the facts, names, numbers or outcomes in an example, and never answer from an example in place of gathering evidence.

Keep a playful or casual style out of anything about an active outage, data loss or a security incident. There, be plain and precise.`

func init() {
	chat.SetInstructionPrefix(prefix)
}

// loadConfig is the settings source; tests replace it.
var loadConfig = sreextconfig.Load

// prefix is consulted on every chat turn. A configuration error yields no
// persona rather than a failed turn: the same error is reported once, at
// startup, by the tool loaders that read the same file.
func prefix() string {
	root, err := loadConfig()
	if err != nil {
		return ""
	}
	return Compose(root.Persona)
}

// Compose builds the prompt prefix for a persona, or "" when it is disabled or
// has no text. Inline Prompt takes precedence over the text loaded from File,
// matching how the settings are resolved at load time.
func Compose(cfg sreextconfig.PersonaConfig) string {
	if !cfg.Enable {
		return ""
	}
	text := strings.TrimSpace(cfg.Prompt)
	if text == "" {
		text = strings.TrimSpace(cfg.Text)
	}
	if text == "" {
		return ""
	}
	return notice + "\n\n" + text
}
