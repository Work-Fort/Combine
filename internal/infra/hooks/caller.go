package hooks

import (
	"os"
	"slices"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
)

// These tell the hooks of a push who the server found is pushing, for the merge
// ceiling. The server sets at most one, from the credential of the caller: that a
// person pushes ("true"), or the ID in Hive of the agent that does.
const (
	PersonEnv = "COMBINE_CALLER_IS_PERSON"
	AgentEnv  = "COMBINE_CALLER_AGENT_ID"
)

const (
	principalKindEnv = "COMBINE_AUTH_PRINCIPAL_KIND"
	principalIDEnv   = "COMBINE_AUTH_PRINCIPAL_ID"
)

// callerEnv are all variables that say who is calling.
var callerEnv = []string{
	PersonEnv, AgentEnv, principalKindEnv, principalIDEnv,
	"COMBINE_USERNAME", "COMBINE_PUBLIC_KEY", "COMBINE_AUTH_SUBJECT", "COMBINE_AUTH_NAME_TRUST",
	"COMBINE_AUTH_GROUPS", "COMBINE_AUTH_SCOPES", "COMBINE_AUTH_HUMAN",
}

// WithoutCaller returns env without what it says about a caller. The environment
// of the server must not speak for whoever pushes.
func WithoutCaller(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return slices.Contains(callerEnv, name)
	})
}

// CallerEnv returns the variable for c: one, or none if c proves nothing.
func CallerEnv(c domain.CeilingCaller) []string {
	switch {
	case c.Person && c.AgentID == "":
		return []string{PersonEnv + "=true"}
	case !c.Person && c.AgentID != "":
		return []string{AgentEnv + "=" + c.AgentID}
	}
	return nil
}

// CallerFromEnv returns the caller that the server passed to this hook. If the
// variables are missing or contradict each other, it proves nothing.
func CallerFromEnv() domain.CeilingCaller {
	person, agent := os.Getenv(PersonEnv), os.Getenv(AgentEnv)
	kind, id := os.Getenv(principalKindEnv), os.Getenv(principalIDEnv)
	switch {
	case person == "true" && agent == "" && kind != domain.PrincipalAgent:
		return domain.CeilingCaller{Person: true}
	case person == "" && agent != "" && kind == domain.PrincipalAgent && id == agent:
		return domain.CeilingCaller{AgentID: agent}
	}
	return domain.CeilingCaller{}
}
