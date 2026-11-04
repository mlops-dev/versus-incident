package jira

import (
	"encoding/json"
	"strings"

	"github.com/VersusControl/versus-incident/pkg/sreext/textutil"
)

// maxADFTextBytes bounds the flattened text so a very large description cannot
// blow up the model context. Matches the output-bounding convention the other
// read-only tools follow.
const maxADFTextBytes = 8 * 1024

// adfNode is the minimal shape of an Atlassian Document Format node. ADF is a
// recursive tree: a node carries a type, optional leaf text, optional child
// nodes, and (for media) attrs. Only the fields needed to flatten to plain
// text are decoded; unknown fields are ignored.
type adfNode struct {
	Type    string         `json:"type"`
	Text    string         `json:"text,omitempty"`
	Content []adfNode      `json:"content,omitempty"`
	Attrs   map[string]any `json:"attrs,omitempty"`
}

// ADFToText flattens a Jira ADF document to plain text for the model. It walks
// the tree depth-first collecting text leaves, inserts newlines at block
// boundaries, and renders a media node as a marker (the image bytes are
// fetched separately, not inlined here). Unknown node types are traversed for
// their children rather than erroring, so a format the renderer does not model
// still contributes its text. A non-ADF or unparseable input yields "".
func ADFToText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var root adfNode
	if err := json.Unmarshal(raw, &root); err != nil {
		return ""
	}
	var b strings.Builder
	writeADF(&b, &root)
	return textutil.TruncateUTF8(strings.TrimSpace(b.String()), maxADFTextBytes)
}

// blockTypes are ADF nodes that introduce a line break after their content, so
// paragraphs and list items read as separate lines instead of one run-on.
var blockTypes = map[string]bool{
	"paragraph": true, "heading": true, "listItem": true,
	"blockquote": true, "codeBlock": true, "tableRow": true,
}

// writeADF is the single recursive rule: emit a text leaf or a media marker,
// otherwise recurse into children, adding a newline after a block node.
func writeADF(b *strings.Builder, n *adfNode) {
	switch n.Type {
	case "text":
		b.WriteString(n.Text)
		return
	case "media", "mediaInline":
		// A media leaf carries the real attrs (alt/id). Container nodes
		// (mediaSingle/mediaGroup) are not handled here — they recurse like any
		// other block so this leaf is reached with its attrs intact. The image
		// itself is fetched via its attachment URL; here we only mark its
		// position so the surrounding text keeps its meaning.
		name, _ := n.Attrs["alt"].(string)
		if name == "" {
			name, _ = n.Attrs["id"].(string)
		}
		b.WriteString("[image")
		if name != "" {
			b.WriteString(": " + name)
		}
		b.WriteString("]")
		return
	case "hardBreak":
		b.WriteByte('\n')
		return
	}
	for i := range n.Content {
		writeADF(b, &n.Content[i])
	}
	if blockTypes[n.Type] {
		b.WriteByte('\n')
	}
}
