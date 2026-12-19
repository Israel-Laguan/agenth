// Package capabilities retains the builtin harness adapter API.
package capabilities

import "agentd/internal/capability"

// Registry and CapabilityAdapter remain aliases for the shared contract.
type Registry = capability.Registry
type CapabilityAdapter = capability.CapabilityAdapter

// NewRegistry is the shared core constructor retained for compatibility.
var NewRegistry = capability.NewRegistry
