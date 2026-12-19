package context

import (
	"strings"

	"agentd/internal/models"
)

// ParseGoalProgress extracts completed and blocked criteria markers from the
// model's response text. The model is expected to emit lines like:
//
//	[COMPLETED] criterion text
//	[BLOCKED] criterion text
func ParseGoalProgress(content string) (completed, blocked []string) {
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		for _, marker := range []string{"[COMPLETED]", "[BLOCKED]"} {
			if len(trimmed) < len(marker) || !strings.EqualFold(trimmed[:len(marker)], marker) {
				continue
			}
			v := strings.TrimSpace(trimmed[len(marker):])
			if v == "" {
				continue
			}
			if marker == "[COMPLETED]" {
				completed = append(completed, v)
			} else {
				blocked = append(blocked, v)
			}
			break
		}
	}
	return completed, blocked
}

// GoalFromTask lives in models (T-066/T-082); this alias keeps the harness
// compiling unchanged until it leaves.
var GoalFromTask = models.GoalFromTask
