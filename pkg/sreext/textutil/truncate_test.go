package textutil

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncateUTF8(t *testing.T) {
	cases := []struct {
		name string
		in   string
		max  int
		want string
	}{
		{"shorter than limit is unchanged", "abc", 10, "abc"},
		{"exactly at limit is unchanged", "abc", 3, "abc"},
		{"ascii cut", "abcdef", 4, "abcd"},
		{"empty", "", 5, ""},
		{"zero limit", "abc", 0, ""},
		{"negative limit", "abc", -1, ""},
		{"cut on a character boundary", "한글", 3, "한"},
		{"cut one byte into a character backs up", "한글", 4, "한"},
		{"cut two bytes into a character backs up", "한글", 5, "한"},
		{"limit smaller than the first character yields empty", "한글", 2, ""},
		{"four byte character", "a😀b", 3, "a"},
		{"four byte character boundary", "a😀b", 5, "a😀"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := TruncateUTF8(tc.in, tc.max)
			if got != tc.want {
				t.Fatalf("TruncateUTF8(%q, %d) = %q; want %q", tc.in, tc.max, got, tc.want)
			}
			if !utf8.ValidString(got) {
				t.Fatalf("result %q is not valid UTF-8", got)
			}
		})
	}
}

// For every limit, a valid input stays valid, within bounds, and loses less than
// one character.
func TestTruncateUTF8EveryLimit(t *testing.T) {
	in := strings.Repeat("a한😀", 8)
	for max := 0; max <= len(in)+2; max++ {
		got := TruncateUTF8(in, max)
		if !utf8.ValidString(got) {
			t.Fatalf("max=%d: %q is not valid UTF-8", max, got)
		}
		if len(got) > max {
			t.Fatalf("max=%d: len %d exceeds the limit", max, len(got))
		}
		if !strings.HasPrefix(in, got) {
			t.Fatalf("max=%d: %q is not a prefix of the input", max, got)
		}
		if max <= len(in) && max-len(got) >= utf8.UTFMax {
			t.Fatalf("max=%d: dropped %d bytes, more than one character", max, max-len(got))
		}
	}
}

// Invalid input is the caller's problem, but it must not panic or loop.
func TestTruncateUTF8InvalidInputDoesNotPanic(t *testing.T) {
	_ = TruncateUTF8("\xff\xfe\xfd\xfc", 2)
	_ = TruncateUTF8(strings.Repeat("\x80", 100), 10)
}
