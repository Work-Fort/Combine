package domain

import (
	"slices"
	"strings"
	"testing"
)

func TestHookCallerFrom(t *testing.T) {
	person, lead := CeilingCaller{Person: true}, CeilingCaller{AgentID: "lead"}
	agent := []string{"COMBINE_AUTH_PRINCIPAL_KIND=agent", "COMBINE_AUTH_PRINCIPAL_ID=lead"}
	for name, c := range map[string]struct {
		env  []string
		want CeilingCaller
	}{
		"person":                        {HookCallerEnv(person), person},
		"agent":                         {slices.Concat(HookCallerEnv(lead), agent), lead},
		"nothing":                       {nil, CeilingCaller{}},
		"an agent without a marker":     {agent, CeilingCaller{}},
		"both":                          {slices.Concat(HookCallerEnv(lead), HookCallerEnv(person), agent), CeilingCaller{}},
		"not a person, and an agent":    {slices.Concat(HookCallerEnv(lead), agent, []string{HookPersonEnv + "=false"}), CeilingCaller{}},
		"a person with an agent's name": {slices.Concat(HookCallerEnv(person), agent), CeilingCaller{}},
		"another agent":                 {slices.Concat([]string{HookAgentEnv + "=other"}, agent), CeilingCaller{}},
		"an agent without a principal":  {HookCallerEnv(lead), CeilingCaller{}},
	} {
		t.Run(name, func(t *testing.T) {
			env := map[string]string{}
			for _, kv := range c.env {
				k, v, _ := strings.Cut(kv, "=")
				env[k] = v
			}
			if got := HookCallerFrom(func(k string) string { return env[k] }); got != c.want {
				t.Errorf("%v = %+v, want %+v", c.env, got, c.want)
			}
		})
	}
	if env := HookCallerEnv(CeilingCaller{Person: true, AgentID: "x"}); env != nil {
		t.Errorf("a caller who is both = %v", env)
	}
}

func TestWithoutHookCallerEnv(t *testing.T) {
	env := []string{"PATH=/bin", HookPersonEnv + "=true", HookAgentEnv + "=x", "COMBINE_AUTH_PRINCIPAL_ID=x", "COMBINE_USERNAME=x", "COMBINE_DATA_PATH=/d"}
	if got := WithoutHookCallerEnv(env); !slices.Equal(got, []string{"PATH=/bin", "COMBINE_DATA_PATH=/d"}) {
		t.Errorf("left %v", got)
	}
}
