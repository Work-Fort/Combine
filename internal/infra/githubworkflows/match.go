package githubworkflows

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
)

// defaultActivities start a pull_request workflow that has no types.
var defaultActivities = []string{"opened", "synchronize", "reopened"}

// Match implements domain.WorkflowFormat.
func (*Format) Match(plan *domain.WorkflowPlan, event domain.WorkflowEvent) domain.WorkflowMatch {
	var out domain.WorkflowMatch
	if plan == nil {
		return out
	}
	diags := newDiagnostics(domain.DefaultWorkflowLimits().MaxDiagnostics)
	for i := range plan.Triggers {
		t := &plan.Triggers[i]
		if matches(diags, t, event) {
			if out.SkipReason = skipReason(event); out.SkipReason == "" {
				out.Matched, out.Trigger = true, t
			}
			break
		}
	}
	out.Diagnostics = diags.sorted()
	return out
}

// skipInstructions in a commit message keep a push or pull request from starting
// workflows:
// https://docs.github.com/en/actions/how-tos/manage-workflow-runs/skip-workflow-runs
var skipInstructions = []string{"[skip ci]", "[ci skip]", "[no ci]", "[skip actions]", "[actions skip]"}

// skipReason says which instruction applies to an event, or returns "".
func skipReason(e domain.WorkflowEvent) string {
	switch e.Kind {
	case domain.WorkflowEventPush, domain.WorkflowEventTag, domain.WorkflowEventPullRequest: // GitHub pushes tags too.
	default:
		return ""
	}
	message := strings.ToLower(e.CommitMessage)
	for _, s := range skipInstructions {
		if strings.Contains(message, s) {
			return "the commit message has " + s
		}
	}
	return ""
}

func matches(d *diagnostics, t *domain.WorkflowTrigger, e domain.WorkflowEvent) bool {
	if t.Event != e.Kind {
		return false
	}
	switch e.Kind {
	case domain.WorkflowEventManual:
		return true
	case domain.WorkflowEventSchedule:
		return e.Schedule == "" || strings.Join(strings.Fields(e.Schedule), " ") == strings.Join(strings.Fields(t.Schedule), " ")
	case domain.WorkflowEventTag:
		return passes(d, t, t.Tags, []string{e.Tag})
	case domain.WorkflowEventPush:
		return passes(d, t, t.Branches, []string{e.Branch}) && pathsPass(d, t, e)
	case domain.WorkflowEventPullRequest:
		activities := t.Activities
		if len(activities) == 0 {
			activities = defaultActivities
		}
		return (e.Activity == "" || slices.Contains(activities, e.Activity)) &&
			passes(d, t, t.Branches, []string{e.Branch}) && pathsPass(d, t, e)
	}
	return false
}

func pathsPass(d *diagnostics, t *domain.WorkflowTrigger, e domain.WorkflowEvent) bool {
	if !t.Paths.Empty() && e.ChangedPaths == nil {
		// GitHub also runs the workflow if it can't tell what changed.
		d.addf(t.Location, domain.WorkflowSeverityWarning, domain.WorkflowChangedPathsUnknown,
			"the changed files aren't known, so the path filter was not applied")
		return true
	}
	return passes(d, t, t.Paths, e.ChangedPaths)
}

// passes reports whether at least one of the names gets through a filter.
func passes(d *diagnostics, t *domain.WorkflowTrigger, f domain.WorkflowFilter, names []string) bool {
	if f.Empty() {
		return true
	}
	include, exclude := compileAll(d, t, f.Include), compileAll(d, t, f.Exclude)
	return slices.ContainsFunc(names, func(name string) bool {
		return (len(f.Include) == 0 || selects(include, name)) && !selects(exclude, name)
	})
}

type pattern struct {
	negative bool
	*regexp.Regexp
}

func compileAll(d *diagnostics, t *domain.WorkflowTrigger, patterns []string) []pattern {
	var out []pattern
	for _, s := range patterns {
		p, err := compile(s)
		if err != nil {
			d.addf(t.Location, domain.WorkflowSeverityError, domain.WorkflowMalformed, "the pattern %s is wrong: %v", short(s), err)
			continue
		}
		out = append(out, p)
	}
	return out
}

// selects applies patterns in order. A later one overrules those before it.
func selects(patterns []pattern, name string) bool {
	selected := false
	for _, p := range patterns {
		if selected == p.negative && p.MatchString(name) {
			selected = !p.negative
		}
	}
	return selected
}

const maxPattern = 1000

// compile translates a filter pattern:
// https://docs.github.com/en/actions/reference/workflows-and-actions/workflow-syntax#filter-pattern-cheat-sheet
func compile(s string) (pattern, error) {
	if len(s) > maxPattern {
		return pattern{}, fmt.Errorf("it is longer than %d bytes", maxPattern)
	}
	rest, negative := strings.CutPrefix(s, "!")
	if rest == "" {
		return pattern{}, errors.New("it is empty")
	}
	// Each token is one group, so that "?" and "+" apply to all of the one before.
	var tokens []string
	runes := []rune(rest)
	for i := 0; i < len(runes); i++ {
		switch c := runes[i]; c {
		case '*':
			if i+1 >= len(runes) || runes[i+1] != '*' {
				tokens = append(tokens, `(?:[^/]*)`)
				continue
			}
			first := i == 0 || runes[i-1] == '/'
			i++
			if first && i+1 < len(runes) && runes[i+1] == '/' {
				i++
				tokens = append(tokens, `(?:(?:.*/)?)`) // also no directory at all
				continue
			}
			tokens = append(tokens, `(?:.*)`)
		case '?', '+':
			if len(tokens) == 0 {
				return pattern{}, fmt.Errorf("nothing is before %q", c)
			}
			tokens[len(tokens)-1] = "(?:" + tokens[len(tokens)-1] + string(c) + ")"
		case '[':
			end := slices.Index(runes[i:], ']')
			if end <= 1 {
				return pattern{}, errors.New(`"[" has no characters or no "]"`)
			}
			var class strings.Builder
			for _, r := range runes[i+1 : i+end] {
				if strings.ContainsRune(`\^[&~`, r) {
					class.WriteByte('\\')
				}
				class.WriteRune(r)
			}
			tokens = append(tokens, "["+class.String()+"]")
			i += end
		case '\\':
			i++
			if i == len(runes) {
				return pattern{}, errors.New(`nothing is after "\"`)
			}
			tokens = append(tokens, "(?:"+regexp.QuoteMeta(string(runes[i]))+")")
		default:
			tokens = append(tokens, "(?:"+regexp.QuoteMeta(string(c))+")")
		}
	}
	re, err := regexp.Compile(`(?s)\A` + strings.Join(tokens, "") + `\z`)
	if err != nil {
		return pattern{}, errors.New("its characters can't be combined like that")
	}
	return pattern{negative, re}, nil
}
