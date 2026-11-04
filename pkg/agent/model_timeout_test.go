package agent

import (
	"strings"
	"testing"
	"time"
)

func TestResolveModelTimeout(t *testing.T) {
	cases := []struct {
		name        string
		raw         string
		want        time.Duration
		wantWarning bool
	}{
		{"empty keeps default silently", "", 0, false},
		{"blank keeps default silently", "   ", 0, false},
		{"zero keeps default silently", "0", 0, false},
		{"zero with unit keeps default silently", "0s", 0, false},
		{"seconds", "120s", 120 * time.Second, false},
		{"minutes", "3m", 3 * time.Minute, false},
		{"surrounding space is trimmed", " 90s ", 90 * time.Second, false},
		{"missing unit is rejected loudly", "120", 0, true},
		{"garbage is rejected loudly", "slow", 0, true},
		{"negative is rejected loudly", "-5s", 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, warning := resolveModelTimeout(tc.raw)
			if got != tc.want {
				t.Fatalf("resolveModelTimeout(%q) = %v; want %v", tc.raw, got, tc.want)
			}
			if (warning != "") != tc.wantWarning {
				t.Fatalf("resolveModelTimeout(%q) warning = %q; wantWarning=%v", tc.raw, warning, tc.wantWarning)
			}
		})
	}
}

// A rejected value must name the offending input so an operator can find it.
func TestResolveModelTimeoutWarningNamesTheValue(t *testing.T) {
	_, warning := resolveModelTimeout("120")
	if !strings.Contains(warning, `"120"`) {
		t.Fatalf("warning %q should quote the rejected value", warning)
	}
}
