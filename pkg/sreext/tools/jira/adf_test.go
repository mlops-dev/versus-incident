package jira

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestADFToText_FlattensParagraphsListsAndMedia(t *testing.T) {
	raw := json.RawMessage(`{
      "type":"doc","version":1,"content":[
        {"type":"paragraph","content":[{"type":"text","text":"training job failed"}]},
        {"type":"bulletList","content":[
          {"type":"listItem","content":[
            {"type":"paragraph","content":[{"type":"text","text":"exit code 137"}]}]}]},
        {"type":"mediaSingle","content":[
          {"type":"media","attrs":{"alt":"error.png","id":"m1"}}]}
      ]}`)
	got := ADFToText(raw)
	for _, want := range []string{"training job failed", "exit code 137", "[image: error.png]"} {
		if !strings.Contains(got, want) {
			t.Fatalf("flattened text %q missing %q", got, want)
		}
	}
	// Block boundaries must separate the two statements onto distinct lines.
	if !strings.Contains(got, "training job failed\n") {
		t.Fatalf("expected newline after paragraph, got %q", got)
	}
}

func TestADFToText_UnknownNodeStillYieldsItsText(t *testing.T) {
	// An unmodeled node type must be traversed for its children, not dropped.
	raw := json.RawMessage(`{"type":"doc","content":[
      {"type":"someFutureBlock","content":[{"type":"text","text":"still visible"}]}]}`)
	if got := ADFToText(raw); !strings.Contains(got, "still visible") {
		t.Fatalf("unknown node text dropped: %q", got)
	}
}

func TestADFToText_EmptyAndInvalid(t *testing.T) {
	if got := ADFToText(nil); got != "" {
		t.Fatalf("nil = %q; want empty", got)
	}
	if got := ADFToText(json.RawMessage(`not json`)); got != "" {
		t.Fatalf("invalid = %q; want empty", got)
	}
}

// Korean text is three bytes per character, so a byte-index cut at the limit
// lands inside a character for most inputs and would emit invalid UTF-8.
func TestADFToText_ClampDoesNotSplitMultibyteCharacters(t *testing.T) {
	for _, filler := range []string{"한", "가나다", "😀"} {
		text := strings.Repeat(filler, maxADFTextBytes) // far past the limit
		raw, _ := json.Marshal(map[string]any{
			"type": "doc",
			"content": []map[string]any{
				{"type": "paragraph", "content": []map[string]any{{"type": "text", "text": text}}},
			},
		})
		got := ADFToText(raw)
		if !utf8.ValidString(got) {
			t.Fatalf("filler %q: clamped text is not valid UTF-8 (cut inside a character)", filler)
		}
		if len(got) > maxADFTextBytes {
			t.Fatalf("filler %q: len = %d; want <= %d", filler, len(got), maxADFTextBytes)
		}
		if len(got) < maxADFTextBytes-utf8.UTFMax {
			t.Fatalf("filler %q: len = %d; clamp discarded more than one character", filler, len(got))
		}
	}
}

func TestADFToText_ClampsOversize(t *testing.T) {
	big := strings.Repeat("x", maxADFTextBytes+500)
	raw, _ := json.Marshal(map[string]any{
		"type": "doc",
		"content": []map[string]any{
			{"type": "paragraph", "content": []map[string]any{{"type": "text", "text": big}}},
		},
	})
	if got := ADFToText(raw); len(got) > maxADFTextBytes {
		t.Fatalf("len = %d; want <= %d", len(got), maxADFTextBytes)
	}
}
