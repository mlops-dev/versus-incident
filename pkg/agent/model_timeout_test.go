package agent

import (
	"strings"
	"testing"
	"time"

	"github.com/VersusControl/versus-incident/pkg/config"
)

func TestResolveModelTimeout(t *testing.T) {
	cases := []struct {
		name        string
		raw         string
		want        time.Duration
		wantWarning bool
	}{
		{"empty keeps default silently", "", DefaultModelTimeout, false},
		{"blank keeps default silently", "   ", DefaultModelTimeout, false},
		{"zero keeps default silently", "0", DefaultModelTimeout, false},
		{"zero with unit keeps default silently", "0s", DefaultModelTimeout, false},
		{"seconds", "120s", 120 * time.Second, false},
		{"minutes", "4m", 4 * time.Minute, false},
		{"surrounding space is trimmed", " 90s ", 90 * time.Second, false},
		{"missing unit is rejected loudly", "120", DefaultModelTimeout, true},
		{"garbage is rejected loudly", "slow", DefaultModelTimeout, true},
		{"negative is rejected loudly", "-5s", DefaultModelTimeout, true},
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

func TestAnalyzeRunTimeout(t *testing.T) {
	cases := []struct {
		raw         string
		want        time.Duration
		wantWarning bool
	}{
		{"", DefaultAnalyzeRunTimeout, false},
		{"0", DefaultAnalyzeRunTimeout, false},
		{"7m", 7 * time.Minute, false},
		{" 90s ", 90 * time.Second, false},
		{"300", DefaultAnalyzeRunTimeout, true}, // no unit
		{"-1m", DefaultAnalyzeRunTimeout, true},
		{"long", DefaultAnalyzeRunTimeout, true},
	}
	for _, tc := range cases {
		got, warning := resolveAnalyzeRunTimeout(tc.raw)
		if got != tc.want || (warning != "") != tc.wantWarning {
			t.Errorf("resolveAnalyzeRunTimeout(%q) = %v, %q; want %v, warning=%v", tc.raw, got, warning, tc.want, tc.wantWarning)
		}
		cfg := config.AgentAIConfig{Analyze: config.AgentAIAnalyzeConfig{RunTimeout: tc.raw}}
		if got := AnalyzeRunTimeout(cfg); got != tc.want {
			t.Errorf("AnalyzeRunTimeout(%q) = %v; want %v", tc.raw, got, tc.want)
		}
	}
}

func TestResolveChatRunTimeout(t *testing.T) {
	cases := []struct {
		raw         string
		want        time.Duration
		wantWarning bool
	}{
		{"", DefaultChatRunTimeout, false},
		{"0s", DefaultChatRunTimeout, false},
		{"15m", 15 * time.Minute, false},
		{"600", DefaultChatRunTimeout, true}, // no unit
		{"-1m", DefaultChatRunTimeout, true},
	}
	for _, tc := range cases {
		got, warning := resolveChatRunTimeout(tc.raw)
		if got != tc.want || (warning != "") != tc.wantWarning {
			t.Errorf("resolveChatRunTimeout(%q) = %v, %q; want %v, warning=%v", tc.raw, got, warning, tc.want, tc.wantWarning)
		}
	}
}

// The defaults must leave each run room for more than one model call.
func TestTimeoutDefaultsLeaveRoomForSeveralCalls(t *testing.T) {
	if DefaultAnalyzeRunTimeout <= DefaultModelTimeout || DefaultChatRunTimeout <= DefaultModelTimeout {
		t.Fatalf("run caps (analyze %s, chat %s) must exceed the model timeout %s", DefaultAnalyzeRunTimeout, DefaultChatRunTimeout, DefaultModelTimeout)
	}
}

// A run cap no longer than one model call is reported, because a run needs
// several calls; a comfortable margin is not.
func TestTimeoutWarnings(t *testing.T) {
	cases := []struct {
		name, model, analyze, chat string
		want                       int
	}{
		{"defaults", "", "", "", 0},
		{"model under both default run caps", "4m", "", "", 0},
		{"model equal to both default run caps", "10m", "", "", 2},
		{"model above both default run caps", "15m", "", "", 2},
		{"analyze cap raised above a long model", "15m", "20m", "", 1},
		{"run caps raised above the model", "15m", "20m", "30m", 0},
		{"analyze cap below the default model", "", "2m", "", 1},
		{"chat cap below the default model", "", "", "1m", 1},
		{"unusable analyze cap", "", "5", "", 1},
		{"unusable model timeout", "120", "", "", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.AgentAIConfig{
				Timeout: tc.model,
				Analyze: config.AgentAIAnalyzeConfig{RunTimeout: tc.analyze},
				Chat:    config.AgentAIChatConfig{RunTimeout: tc.chat},
			}
			if got := timeoutWarnings(cfg); len(got) != tc.want {
				t.Fatalf("warnings = %q; want %d", got, tc.want)
			}
		})
	}
}
