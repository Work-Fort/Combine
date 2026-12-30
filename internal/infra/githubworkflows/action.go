package githubworkflows

import (
	"regexp"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
	"go.yaml.in/yaml/v3"
)

var nodeRuntime = regexp.MustCompile(`^node\d+$`)

// action parses an action.yml, or returns nil if it isn't one.
func (d *document) action(limits domain.WorkflowLimits) *domain.WorkflowLocalAction {
	root := d.root(limits)
	if root == nil {
		return nil
	}
	a := &domain.WorkflowLocalAction{Path: d.file.Path, Location: d.at(root)}
	var runs *yaml.Node
	for _, f := range d.fields(root, "an action") {
		switch f.name {
		case "name":
			a.Name = d.text(f.val, "the name of an action")
		case "author", "description":
			d.text(f.val, "the "+f.name+" of an action")
		case "branding":
			d.data(f.val, place{name: "branding"})
		case "inputs":
			a.Inputs = d.inputs(f.val, nil, inActionDefault)
		case "outputs":
			a.Outputs = d.outputs(f.val, inActionOutput)
		case "runs":
			runs = f.val
		default:
			d.unknown(f, "an action")
		}
	}
	if runs == nil {
		d.failf(root, domain.WorkflowMalformed, `the action has no "runs"`)
		return a
	}
	d.runs(runs, a)
	return a
}

func (d *document) runs(n *yaml.Node, a *domain.WorkflowLocalAction) {
	fields := d.fields(n, "runs")
	using := ""
	for _, f := range fields {
		if f.name == "using" {
			using = d.text(f.val, "using")
			a.Runtime = domain.WorkflowValue{Text: using, Location: d.at(f.val)}
		}
	}
	keys := ""
	switch {
	case using == "composite":
		a.Kind, a.Runtime, keys = domain.WorkflowActionSteps, domain.WorkflowValue{}, "steps"
	case using == "docker":
		a.Kind, a.Runtime, keys = domain.WorkflowActionContainer, domain.WorkflowValue{}, "image env entrypoint pre-entrypoint post-entrypoint args pre-if post-if"
	case nodeRuntime.MatchString(using):
		a.Kind, keys = domain.WorkflowActionScript, "main pre post pre-if post-if"
	default:
		d.failf(n, domain.WorkflowMalformed, "an action can't run with %s", short(using))
		return
	}
	allowed := " " + keys + " "
	for _, f := range fields {
		if f.name == "using" {
			continue
		}
		if !strings.Contains(allowed, " "+f.name+" ") {
			d.unknown(f, "runs with "+using)
			continue
		}
		switch f.name {
		case "steps":
			a.Steps = d.steps(f.val, inActionStep, inActionStepIf, true)
		case "image":
			a.Runtime = d.value(f.val, place{name: "the image of an action"})
			if strings.HasPrefix(a.Runtime.Text, "docker://") {
				d.warnf(f.val, domain.WorkflowUnresolvedReference, "the image %s isn't in the repository", short(a.Runtime.Text))
			}
		case "env":
			a.Environment = d.variables(f.val, inActionArguments)
		case "args":
			a.Arguments = d.values(d.list(f.val, "args"), inActionArguments)
		case "main", "pre", "post", "entrypoint", "pre-entrypoint", "post-entrypoint":
			a.Entrypoints = append(a.Entrypoints, domain.WorkflowVariable{Name: f.name, WorkflowValue: d.value(f.val, place{name: f.name})})
		case "pre-if", "post-if":
			d.value(f.val, inActionStepIf)
			d.unsupported(f, "an action")
		}
	}
	missing := func(what string) { d.failf(n, domain.WorkflowMalformed, "the action has no %s", what) }
	switch a.Kind {
	case domain.WorkflowActionSteps:
		if len(a.Steps) == 0 {
			missing("steps")
		}
	case domain.WorkflowActionContainer:
		if a.Runtime.Text == "" {
			missing("image")
		}
	case domain.WorkflowActionScript:
		found := false
		for _, e := range a.Entrypoints {
			found = found || e.Name == "main" && e.Text != ""
		}
		if !found {
			missing(`"main"`)
		}
	}
}
