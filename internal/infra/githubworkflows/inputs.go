package githubworkflows

import (
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
)

// checkInputs compares the arguments of a local reference with the inputs that its file
// declares. GitHub ignores the case of their names.
func (s *scan) checkInputs(r *domain.WorkflowReference, args []domain.WorkflowVariable, inputs []domain.WorkflowInput, severity domain.WorkflowSeverity) {
	declared := make(map[string]domain.WorkflowInput, len(inputs))
	for _, in := range inputs {
		declared[strings.ToLower(in.Name)] = in
	}
	given := make(map[string]bool, len(args))
	for _, a := range args {
		name := strings.ToLower(a.Name)
		given[name] = true
		in, ok := declared[name]
		if !ok {
			s.addf(a.Location, severity, domain.WorkflowUnknownInput, "%s has no input %s", short(r.Text), short(a.Name))
			continue
		}
		// Without a type it is dynamic, or no single value, which was diagnosed.
		if a.Type != "" && !fits(a.Type, in.Type) {
			s.addf(a.Location, severity, domain.WorkflowWrongInputType, "the input %s of %s must be a %s, not a %s", short(a.Name), short(r.Text), in.Type, a.Type)
		}
	}
	for _, in := range inputs {
		// An empty default is one too, so its place counts, not its text.
		if in.Required && in.Default.Location == (domain.WorkflowLocation{}) && !given[strings.ToLower(in.Name)] {
			s.addf(r.Location, severity, domain.WorkflowMissingInput, "%s needs the input %s", short(r.Text), short(in.Name))
		}
	}
}

// fits reports whether a value can be given to an input of a type. Everything can become
// a string, but GitHub converts nothing to a boolean or number, not even "true".
func fits(value domain.WorkflowValueType, input string) bool {
	switch input {
	case "boolean":
		return value == domain.WorkflowValueBoolean
	case "number":
		return value == domain.WorkflowValueNumber
	}
	return true
}
