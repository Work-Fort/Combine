package hooks

import (
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

func TestCallerFromEnv(t *testing.T) {
	person, lead := domain.CeilingCaller{Person: true}, domain.CeilingCaller{AgentID: "lead"}
	agent := []string{"COMBINE_AUTH_PRINCIPAL_KIND=agent", "COMBINE_AUTH_PRINCIPAL_ID=lead"}
	for name, c := range map[string]struct {
		env  []string
		want domain.CeilingCaller
	}{
		"person":                        {CallerEnv(person), person},
		"agent":                         {slices.Concat(CallerEnv(lead), agent), lead},
		"nothing":                       {nil, domain.CeilingCaller{}},
		"an agent without a marker":     {agent, domain.CeilingCaller{}},
		"both":                          {slices.Concat(CallerEnv(lead), CallerEnv(person), agent), domain.CeilingCaller{}},
		"not a person, and an agent":    {slices.Concat(CallerEnv(lead), agent, []string{PersonEnv + "=false"}), domain.CeilingCaller{}},
		"a person with an agent's name": {slices.Concat(CallerEnv(person), agent), domain.CeilingCaller{}},
		"another agent":                 {slices.Concat([]string{AgentEnv + "=other"}, agent), domain.CeilingCaller{}},
		"an agent without a principal":  {CallerEnv(lead), domain.CeilingCaller{}},
	} {
		t.Run(name, func(t *testing.T) {
			for _, v := range callerEnv {
				t.Setenv(v, "")
			}
			for _, kv := range c.env {
				k, v, _ := strings.Cut(kv, "=")
				t.Setenv(k, v)
			}
			if got := CallerFromEnv(); got != c.want {
				t.Errorf("%v = %+v, want %+v", c.env, got, c.want)
			}
		})
	}
	if env := CallerEnv(domain.CeilingCaller{Person: true, AgentID: "x"}); env != nil {
		t.Errorf("a caller who is both = %v", env)
	}
}

func TestWithoutCaller(t *testing.T) {
	env := []string{"PATH=/bin", PersonEnv + "=true", AgentEnv + "=x", "COMBINE_AUTH_PRINCIPAL_ID=x", "COMBINE_USERNAME=x", "COMBINE_DATA_PATH=/d"}
	if got := WithoutCaller(env); !slices.Equal(got, []string{"PATH=/bin", "COMBINE_DATA_PATH=/d"}) {
		t.Errorf("left %v", got)
	}
}
