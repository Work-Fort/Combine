package domain

import (
	"slices"
	"strings"
)

// These tell the hooks of a push who the server found is pushing, for the merge
// ceiling. The server sets at most one, from the credential of the caller: that a
// person pushes ("true"), or the ID in Hive of the agent that does.
const (
	HookPersonEnv = "COMBINE_CALLER_IS_PERSON"
	HookAgentEnv  = "COMBINE_CALLER_AGENT_ID"
)

const (
	hookPrincipalKindEnv = "COMBINE_AUTH_PRINCIPAL_KIND"
	hookPrincipalIDEnv   = "COMBINE_AUTH_PRINCIPAL_ID"
)

// hookCallerEnv are all variables that say who is calling.
var hookCallerEnv = []string{
	HookPersonEnv, HookAgentEnv, hookPrincipalKindEnv, hookPrincipalIDEnv,
	"COMBINE_USERNAME", "COMBINE_PUBLIC_KEY", "COMBINE_AUTH_SUBJECT", "COMBINE_AUTH_NAME_TRUST",
	"COMBINE_AUTH_GROUPS", "COMBINE_AUTH_SCOPES", "COMBINE_AUTH_HUMAN",
}

// WithoutHookCallerEnv returns env without what it says about a caller. The
// environment of the server must not speak for whoever pushes.
func WithoutHookCallerEnv(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return slices.Contains(hookCallerEnv, name)
	})
}

// HookCallerEnv returns the variable for c: one, or none if c proves nothing.
func HookCallerEnv(c CeilingCaller) []string {
	switch {
	case c.Person && c.AgentID == "":
		return []string{HookPersonEnv + "=true"}
	case !c.Person && c.AgentID != "":
		return []string{HookAgentEnv + "=" + c.AgentID}
	}
	return nil
}

// HookCallerFrom returns the caller that the server passed to a hook, whose
// environment getenv reads. If the variables are missing or contradict each other,
// it proves nothing.
func HookCallerFrom(getenv func(string) string) CeilingCaller {
	person, agent := getenv(HookPersonEnv), getenv(HookAgentEnv)
	kind, id := getenv(hookPrincipalKindEnv), getenv(hookPrincipalIDEnv)
	switch {
	case person == "true" && agent == "" && kind != PrincipalAgent:
		return CeilingCaller{Person: true}
	case person == "" && agent != "" && kind == PrincipalAgent && id == agent:
		return CeilingCaller{AgentID: agent}
	}
	return CeilingCaller{}
}
