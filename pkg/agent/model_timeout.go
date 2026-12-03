package agent

import (
	"fmt"
	"strings"
	"time"

	chatagent "github.com/VersusControl/versus-incident/pkg/agent/ai/chat"
	"github.com/VersusControl/versus-incident/pkg/config"
)

// Defaults for the model time limits. They are sized for a model that thinks
// before it answers, where one call can take minutes: a run makes several model
// calls (tool choices, then the final answer), so each run cap leaves room for
// more than one call at the per-call limit.
const (
	// DefaultModelTimeout caps one model request, from sending the prompt to
	// the last token of the reply.
	DefaultModelTimeout = 3 * time.Minute
	// DefaultAnalyzeRunTimeout caps one whole analyze run. The tools are
	// withdrawn once less than one model call's time is left, so with a 3m
	// model timeout the run investigates for about 7 of its 10 minutes.
	DefaultAnalyzeRunTimeout = 10 * time.Minute
	// DefaultChatRunTimeout caps one whole chat turn.
	DefaultChatRunTimeout = chatagent.DefaultRunTimeout
)

// resolveDuration parses an optional duration setting, returning def when it is
// empty, zero or unusable.
//
// An unusable value is reported through the returned warning instead of being
// dropped silently: a duration without a unit (such as "120") fails to parse,
// and falling back to the default without a trace would reproduce exactly the
// early-timeout symptom these settings exist to fix.
func resolveDuration(setting, raw, example string, def time.Duration) (timeout time.Duration, warning string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def, ""
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil || parsed < 0 {
		return def, fmt.Sprintf("%s %q is not a valid duration such as %q; using the default %s", setting, raw, example, def)
	}
	if parsed == 0 {
		return def, ""
	}
	return parsed, ""
}

// resolveModelTimeout returns the per-request model timeout handed to the
// detect, analyze and chat agents.
func resolveModelTimeout(raw string) (time.Duration, string) {
	return resolveDuration("ai.timeout", raw, "3m", DefaultModelTimeout)
}

func resolveAnalyzeRunTimeout(raw string) (time.Duration, string) {
	return resolveDuration("ai.analyze.run_timeout", raw, "10m", DefaultAnalyzeRunTimeout)
}

func resolveChatRunTimeout(raw string) (time.Duration, string) {
	return resolveDuration("ai.chat.run_timeout", raw, "10m", DefaultChatRunTimeout)
}

// AnalyzeRunTimeout is the ceiling for one analyze run under cfg. Problems with
// the setting are reported once at startup, so this read stays silent.
func AnalyzeRunTimeout(cfg config.AgentAIConfig) time.Duration {
	timeout, _ := resolveAnalyzeRunTimeout(cfg.Analyze.RunTimeout)
	return timeout
}

// timeoutWarnings reports settings that are unusable or leave a run unable to
// finish. A run cap no longer than one model call means a single slow call uses
// the whole budget, while a run needs several calls.
func timeoutWarnings(cfg config.AgentAIConfig) []string {
	model, warning := resolveModelTimeout(cfg.Timeout)
	warnings := appendWarning(nil, warning)
	runs := []struct {
		setting string
		resolve func(string) (time.Duration, string)
		raw     string
	}{
		{"ai.analyze.run_timeout", resolveAnalyzeRunTimeout, cfg.Analyze.RunTimeout},
		{"ai.chat.run_timeout", resolveChatRunTimeout, cfg.Chat.RunTimeout},
	}
	for _, run := range runs {
		limit, warning := run.resolve(run.raw)
		warnings = appendWarning(warnings, warning)
		if limit <= model {
			warnings = append(warnings, fmt.Sprintf("%s (%s) is not longer than ai.timeout (%s); one slow model call can use the whole run, which needs several calls", run.setting, limit, model))
		}
	}
	return warnings
}

func appendWarning(warnings []string, warning string) []string {
	if warning == "" {
		return warnings
	}
	return append(warnings, warning)
}
