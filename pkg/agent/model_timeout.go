package agent

import (
	"fmt"
	"strings"
	"time"
)

// resolveModelTimeout turns the configured ai.timeout into the per-request
// model timeout handed to the detect, analyze and chat agents. A zero result
// means "no override", which leaves the model layer's own default in force.
//
// An unusable value is reported through the returned warning instead of being
// dropped silently: a duration without a unit (such as "120") fails to parse,
// and falling back to the default without a trace would reproduce exactly the
// early-timeout symptom the setting exists to fix.
func resolveModelTimeout(raw string) (timeout time.Duration, warning string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, ""
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil || parsed < 0 {
		return 0, fmt.Sprintf("ai.timeout %q is not a valid duration such as \"120s\"; keeping the default model timeout", raw)
	}
	return parsed, ""
}
