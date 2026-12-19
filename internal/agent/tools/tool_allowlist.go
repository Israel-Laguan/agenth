package tools

import (
	"agentd/internal/agent/hooks"

	"agentd/internal/gateway"
)

// ProfileAllowlist turns a profile's AllowedTools into the set that the offered
// list and the dispatch veto check against. It returns nil when no allowlist is
// set, and nil means every tool is allowed.
var (
	ProfileAllowlist = hooks.ProfileAllowlist
	AllowsTool       = hooks.AllowsTool
)

// FilterAllowedTools keeps only the offered tools that an allowlist lists. A nil
// allowlist returns the inputs unchanged.
func FilterAllowedTools(
	tools []gateway.ToolDefinition,
	index map[string]string,
	allowed map[string]bool,
) ([]gateway.ToolDefinition, map[string]string) {
	if allowed == nil {
		return tools, index
	}
	return filterToolsByNames(tools, index, allowed)
}
