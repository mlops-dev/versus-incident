// Package textutil holds small text helpers shared by the sreext tools.
package textutil

import "unicode/utf8"

// TruncateUTF8 returns s cut to at most max bytes without splitting a
// character. A byte-index cut lands inside a multibyte character for most
// non-ASCII text (Korean is three bytes per character) and leaves a malformed
// tail that is later emitted as a replacement character. The cut backs up to
// the start of the character it would have split.
func TruncateUTF8(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
