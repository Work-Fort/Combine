package githubworkflows

import (
	"regexp"
	"slices"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/robfig/cron/v3"
	"go.yaml.in/yaml/v3"
)

// jobID is the syntax of the IDs of jobs and steps.
var jobID = identifier

// scopes are the permissions that a workflow's token can have.
var scopes = []string{
	"actions", "artifact-metadata", "attestations", "checks", "contents", "deployments", "discussions", "id-token",
	"issues", "models", "packages", "pages", "pull-requests", "repository-projects", "security-events", "statuses",
}

// otherEvents are events of GitHub that Combine doesn't have.
var otherEvents = []string{
	"branch_protection_rule", "check_run", "check_suite", "create", "delete", "deployment", "deployment_status",
	"discussion", "discussion_comment", "fork", "gollum", "image_version", "issue_comment", "issues", "label",
	"merge_group", "milestone", "page_build", "public", "pull_request_review", "pull_request_review_comment",
	"pull_request_target", "registry_package", "release", "repository_dispatch", "status", "watch", "workflow_run",
}

// workflow parses a workflow file, or returns nil if it isn't one.
func (d *document) workflow(limits domain.WorkflowLimits) *domain.WorkflowPlan {
	root := d.root(limits)
	if root == nil {
		return nil
	}
	plan := &domain.WorkflowPlan{WorkflowFile: d.file, Name: d.file.Path}
	var on, jobs bool
	for _, f := range d.fields(root, "a workflow") {
		switch f.name {
		case "name":
			if name := d.text(f.val, "the name of a workflow"); name != "" {
				plan.Name = name
			}
		case "run-name":
			plan.RunName = d.value(f.val, inRunName)
		case "on":
			on = true
			plan.Triggers = d.triggers(f.val)
		case "env":
			plan.Environment = d.variables(f.val, inEnv)
		case "defaults":
			plan.Defaults = d.defaults(f.val, place{name: "defaults"})
		case "permissions":
			plan.Permissions = d.permissions(f)
		case "concurrency":
			plan.Concurrency = d.concurrency(f.val, inConcurrency)
		case "jobs":
			jobs = true
			for _, j := range d.fields(f.val, "jobs") {
				plan.Jobs = append(plan.Jobs, d.job(j))
			}
		default:
			d.unknown(f, "a workflow")
		}
	}
	if !on || len(plan.Triggers) == 0 {
		d.failf(root, domain.WorkflowMalformed, `the workflow has no trigger in "on"`)
	}
	if !jobs || len(plan.Jobs) == 0 {
		d.failf(root, domain.WorkflowMalformed, "the workflow has no jobs")
	}
	d.needs(plan)
	return plan
}

func (d *document) triggers(n *yaml.Node) []domain.WorkflowTrigger {
	var out []domain.WorkflowTrigger
	if resolve(n).Kind == yaml.MappingNode {
		for _, f := range d.fields(n, "on") {
			out = append(out, d.trigger(f)...)
		}
		return out
	}
	for _, event := range d.items(n, "on") {
		out = append(out, d.trigger(field{name: d.text(event, "an event"), key: event})...)
	}
	return out
}

// trigger returns the triggers of one event. A push is two of them, for branches and
// for tags. The field has no value if only the event's name is in the file.
func (d *document) trigger(f field) []domain.WorkflowTrigger {
	what := "the event " + f.name
	t := domain.WorkflowTrigger{Name: f.name, Location: d.at(f.key)}
	var options []field
	if f.val != nil && f.name != "schedule" && f.name != "" && !slices.Contains(otherEvents, f.name) {
		options = d.fields(f.val, what)
	}
	switch f.name {
	case string(domain.WorkflowEventPush): // GitHub has the same name for it.
		t.Event = domain.WorkflowEventPush
		for _, o := range options {
			if !d.filter(o, &t, true) {
				d.unknown(o, what)
			}
		}
		d.oneFilter(f, t)
		tag := t
		tag.Event = domain.WorkflowEventTag
		// GitHub doesn't apply path filters to tags.
		tag.Branches, tag.Paths, t.Tags = domain.WorkflowFilter{}, domain.WorkflowFilter{}, domain.WorkflowFilter{}
		switch {
		case !t.Branches.Empty() && tag.Tags.Empty():
			return []domain.WorkflowTrigger{t}
		case t.Branches.Empty() && !tag.Tags.Empty():
			return []domain.WorkflowTrigger{tag}
		}
		return []domain.WorkflowTrigger{t, tag}
	case "pull_request":
		t.Event = domain.WorkflowEventPullRequest
		for _, o := range options {
			if o.name == "types" {
				for _, n := range d.items(o.val, "types") {
					t.Activities = append(t.Activities, d.text(n, "a type of pull_request"))
				}
			} else if !d.filter(o, &t, false) {
				d.unknown(o, what)
			}
		}
		d.oneFilter(f, t)
	case "schedule":
		return d.schedules(f, t)
	case "workflow_dispatch":
		t.Event = domain.WorkflowEventManual
		for _, o := range options {
			if o.name == "inputs" {
				t.Inputs = d.inputs(o.val, []string{"string", "choice", "boolean", "number", "environment"}, inInputDefault)
			} else {
				d.unknown(o, what)
			}
		}
	case "workflow_call":
		t.Event = domain.WorkflowEventCall
		for _, o := range options {
			switch o.name {
			case "inputs":
				t.Inputs = d.inputs(o.val, []string{"string", "boolean", "number"}, inInputDefault)
				for _, in := range t.Inputs {
					if in.Type == "" {
						d.addf(in.Location, domain.WorkflowSeverityError, domain.WorkflowMalformed, "the input %s has no type", short(in.Name))
					}
				}
			case "secrets":
				t.Secrets = d.inputs(o.val, nil, place{name: "a secret"})
			case "outputs":
				t.Outputs = d.outputs(o.val, inCallOutput)
			default:
				d.unknown(o, what)
			}
		}
	default:
		t.Event = domain.WorkflowEventOther
		if slices.Contains(otherEvents, f.name) {
			d.warnf(f.key, domain.WorkflowUnsupportedTrigger, "Combine doesn't have the event %s, so it never starts this workflow", short(f.name))
		} else {
			d.failf(f.key, domain.WorkflowUnsupportedTrigger, "there is no event %s", short(f.name))
		}
	}
	return []domain.WorkflowTrigger{t}
}

// filter reads one of the filters for branches, tags and paths into a trigger.
func (d *document) filter(o field, t *domain.WorkflowTrigger, tags bool) bool {
	var to *[]string
	switch o.name {
	case "branches":
		to = &t.Branches.Include
	case "branches-ignore":
		to = &t.Branches.Exclude
	case "paths":
		to = &t.Paths.Include
	case "paths-ignore":
		to = &t.Paths.Exclude
	case "tags":
		to = &t.Tags.Include
	case "tags-ignore":
		to = &t.Tags.Exclude
	}
	if to == nil || !tags && strings.HasPrefix(o.name, "tags") {
		return false
	}
	nodes := d.items(o.val, o.name)
	if len(nodes) == 0 {
		d.failf(o.key, domain.WorkflowMalformed, "%s has no patterns", o.name)
	}
	for _, n := range nodes {
		s := d.text(n, "a pattern")
		if _, err := compile(s); err != nil {
			d.failf(n, domain.WorkflowMalformed, "the pattern %s is wrong: %v", short(s), err)
		}
		*to = append(*to, s)
	}
	return true
}

func (d *document) oneFilter(f field, t domain.WorkflowTrigger) {
	names := []string{"branches", "tags", "paths"}
	for i, filter := range []domain.WorkflowFilter{t.Branches, t.Tags, t.Paths} {
		if len(filter.Include) > 0 && len(filter.Exclude) > 0 {
			d.failf(f.key, domain.WorkflowMalformed, "the event %s can't have both %s and %s-ignore", f.name, names[i], names[i])
		}
	}
}

func (d *document) schedules(f field, t domain.WorkflowTrigger) []domain.WorkflowTrigger {
	var out []domain.WorkflowTrigger
	t.Event = domain.WorkflowEventSchedule
	if f.val != nil {
		for _, n := range d.list(f.val, "schedule") {
			for _, o := range d.fields(n, "an entry of schedule") {
				if o.name != "cron" {
					d.unknown(o, "an entry of schedule")
					continue
				}
				s := t
				s.Schedule, s.Location = d.text(o.val, "cron"), d.at(o.val)
				_, err := cron.ParseStandard(s.Schedule)
				if err != nil || len(strings.Fields(s.Schedule)) != 5 {
					d.failf(o.val, domain.WorkflowMalformed, "%s isn't a cron expression with five fields", short(s.Schedule))
				}
				out = append(out, s)
			}
		}
	}
	if len(out) == 0 {
		d.failf(f.key, domain.WorkflowMalformed, "schedule has no cron expressions")
	}
	return out
}

// inputs reads declarations. Without types they have none, as secrets and the inputs
// of actions.
func (d *document) inputs(n *yaml.Node, types []string, defaults place) []domain.WorkflowInput {
	var out []domain.WorkflowInput
	for _, f := range d.fields(n, "inputs") {
		in := domain.WorkflowInput{Name: f.name, Location: d.at(f.key)}
		for _, o := range d.fields(f.val, "an input") {
			switch {
			case o.name == "description", o.name == "deprecationMessage":
				d.text(o.val, o.name)
			case o.name == "required":
				in.Required = d.boolean(o.val, "required")
			case o.name == "default":
				in.Default = d.value(o.val, defaults)
			case o.name == "type" && types != nil:
				in.Type = d.text(o.val, "the type of an input")
				if !slices.Contains(types, in.Type) {
					d.failf(o.val, domain.WorkflowMalformed, "an input here can't have the type %s", short(in.Type))
				}
			case o.name == "options" && slices.Contains(types, "choice"):
				for _, c := range d.list(o.val, "options") {
					in.Options = append(in.Options, d.text(c, "an option"))
				}
			default:
				d.unknown(o, "an input")
			}
		}
		out = append(out, in)
	}
	return out
}

// outputs reads outputs that have a description and a value.
func (d *document) outputs(n *yaml.Node, in place) []domain.WorkflowVariable {
	var out []domain.WorkflowVariable
	for _, f := range d.fields(n, "outputs") {
		v := domain.WorkflowVariable{Name: f.name, WorkflowValue: domain.WorkflowValue{Location: d.at(f.key)}}
		for _, o := range d.fields(f.val, "an output") {
			switch o.name {
			case "description":
				d.text(o.val, o.name)
			case "value":
				v.WorkflowValue = d.value(o.val, in)
			default:
				d.unknown(o, "an output")
			}
		}
		out = append(out, v)
	}
	return out
}

func (d *document) defaults(n *yaml.Node, in place) domain.WorkflowDefaults {
	var out domain.WorkflowDefaults
	for _, f := range d.fields(n, "defaults") {
		if f.name != "run" {
			d.unknown(f, "defaults")
			continue
		}
		for _, o := range d.fields(f.val, "the defaults of run") {
			switch o.name {
			case "shell":
				out.Shell = d.value(o.val, in)
			case "working-directory":
				out.WorkingDirectory = d.value(o.val, in)
			default:
				d.unknown(o, "the defaults of run")
			}
		}
	}
	return out
}

func (d *document) permissions(f field) *domain.WorkflowPermissions {
	out := &domain.WorkflowPermissions{Location: d.at(f.key)}
	const noOIDC = "Combine has no identity tokens (OIDC): %s asks for one"
	if isScalar(f.val) && !isNull(f.val) {
		out.All = d.text(f.val, "permissions")
		switch out.All {
		case "read-all":
		case "write-all":
			d.failf(f.val, domain.WorkflowUnsupportedIdentity, noOIDC, `"write-all"`)
		default:
			d.failf(f.val, domain.WorkflowMalformed, "permissions can't be %s", short(out.All))
		}
		return out
	}
	for _, s := range d.fields(f.val, "permissions") {
		v := d.value(s.val, place{name: "a permission"})
		out.Scopes = append(out.Scopes, domain.WorkflowVariable{Name: s.name, WorkflowValue: v})
		if !slices.Contains(scopes, s.name) {
			d.unknown(s, "permissions")
		}
		if !slices.Contains([]string{"read", "write", "none"}, v.Text) {
			d.failf(s.val, domain.WorkflowMalformed, "a permission must be read, write or none")
		}
		if s.name == "id-token" && v.Text == "write" {
			d.failf(s.key, domain.WorkflowUnsupportedIdentity, noOIDC, `"id-token: write"`)
		}
	}
	return out
}

func (d *document) concurrency(n *yaml.Node, in place) *domain.WorkflowConcurrency {
	out := &domain.WorkflowConcurrency{}
	if isScalar(n) {
		out.Group = d.value(n, in)
	} else {
		for _, f := range d.fields(n, "concurrency") {
			switch f.name {
			case "group":
				out.Group = d.value(f.val, in)
			case "cancel-in-progress":
				out.CancelRunning = d.value(f.val, in)
			default:
				d.unknown(f, "concurrency")
			}
		}
	}
	if out.Group.Text == "" {
		d.failf(n, domain.WorkflowMalformed, "concurrency has no group")
	}
	return out
}

func (d *document) job(f field) domain.WorkflowJob {
	what := "the job " + short(f.name)
	j := domain.WorkflowJob{ID: f.name, Location: d.at(f.key)}
	if !jobID.MatchString(f.name) {
		d.failf(f.key, domain.WorkflowMalformed, "%s can't be the ID of a job", short(f.name))
	}
	var runsOn, steps bool
	var onlySteps []field // keys that a job that calls a workflow can't have
	fields := d.fields(f.val, what)
	for _, o := range fields {
		switch o.name {
		case "runs-on", "steps", "env", "defaults", "container", "services", "outputs", "timeout-minutes", "continue-on-error", "environment":
			onlySteps = append(onlySteps, o)
		}
		switch o.name {
		case "name":
			j.Name = d.value(o.val, inJobName)
		case "runs-on":
			runsOn = true
			j.Runner = d.runner(o)
		case "needs":
			for _, n := range d.items(o.val, "needs") {
				j.Needs = append(j.Needs, domain.WorkflowNeed{Job: d.text(n, "needs"), Location: d.at(n)})
			}
		case "if":
			j.Condition = d.value(o.val, inJobIf)
		case "env":
			j.Environment = d.variables(o.val, inJobEnv)
		case "defaults":
			j.Defaults = d.defaults(o.val, inDefaults)
		case "permissions":
			j.Permissions = d.permissions(o)
		case "concurrency":
			j.Concurrency = d.concurrency(o.val, inJobConcurrency)
		case "strategy":
			j.Matrix = d.strategy(o)
		case "container":
			c := d.container(o)
			j.Container = &c
		case "services":
			for _, s := range d.fields(o.val, "services") {
				j.Services = append(j.Services, domain.WorkflowService{Name: s.name, WorkflowContainer: d.container(s)})
			}
		case "steps":
			steps = true
			j.Steps = d.steps(o.val, inStep, inStepIf, false)
		case "outputs":
			j.Outputs = d.variables(o.val, inJobOutput)
		case "timeout-minutes":
			j.TimeoutMinutes = d.value(o.val, inJobSetting)
		case "continue-on-error":
			j.ContinueOnError = d.value(o.val, inJobSetting)
		case "uses":
			j.Calls = d.reference(o.val)
		case "with":
			j.Arguments = d.variables(o.val, inJobWith)
		case "secrets":
			if isScalar(o.val) && !isNull(o.val) {
				if d.text(o.val, "secrets") != "inherit" {
					d.failf(o.val, domain.WorkflowMalformed, `secrets must be a mapping or "inherit"`)
				}
				j.InheritSecrets = true
			} else {
				j.Secrets = d.variables(o.val, inJobSecret)
			}
			d.warnf(o.key, domain.WorkflowUnsupportedContext, "%s passes secrets on, which aren't in the repository", what)
		case "environment", "snapshot":
			d.unsupported(o, "a job")
		default:
			d.unknown(o, "a job")
		}
	}
	switch {
	case j.Calls != nil:
		for _, o := range onlySteps {
			d.failf(o.key, domain.WorkflowMalformed, "%s calls a workflow, so it can't have %s", what, short(o.name))
		}
	default:
		if !runsOn {
			d.failf(f.key, domain.WorkflowMalformed, `%s has no "runs-on"`, what)
		}
		if !steps || len(j.Steps) == 0 {
			d.failf(f.key, domain.WorkflowMalformed, "%s has no steps", what)
		}
		for _, o := range fields {
			if o.name == "with" || o.name == "secrets" {
				d.failf(o.key, domain.WorkflowMalformed, "%s calls no workflow, so it can't have %s", what, short(o.name))
			}
		}
	}
	d.checkRunner(&j)
	j.Artifacts = artifacts(j.Steps)
	return j
}

func (d *document) runner(f field) domain.WorkflowRunner {
	out := domain.WorkflowRunner{Location: d.at(f.key)}
	labels := f.val
	if f.val.Kind == yaml.MappingNode {
		labels = nil
		for _, o := range d.fields(f.val, "runs-on") {
			switch o.name {
			case "group":
				out.Group = d.value(o.val, inRunsOn)
			case "labels":
				labels = o.val
			default:
				d.unknown(o, "runs-on")
			}
		}
	}
	if labels != nil {
		out.Labels = d.values(d.items(labels, "runs-on"), inRunsOn)
	}
	if len(out.Labels) == 0 && out.Group.Text == "" {
		d.failf(f.key, domain.WorkflowMalformed, "runs-on names no runner")
	}
	return out
}

var knownRunner = regexp.MustCompile(`^(?:ubuntu-(?:latest|slim|\d+\.\d+)(?:-arm)?|self-hosted|linux|x64|arm|arm64)$`)

const maxLabels = 50

// checkRunner checks the labels of a job, for all variants of its matrix.
func (d *document) checkRunner(j *domain.WorkflowJob) {
	if g := j.Runner.Group; g.Text != "" {
		d.addf(g.Location, domain.WorkflowSeverityWarning, domain.WorkflowUnsupportedRunner, "Combine doesn't know the runner group %s", short(g.Text))
	}
	for i, l := range j.Runner.Labels {
		if i == maxLabels {
			d.addf(l.Location, domain.WorkflowSeverityError, domain.WorkflowMalformed, "runs-on has more than %d labels", maxLabels)
			break
		}
		names, ok := expand(l.Text, j.Matrix)
		if !ok {
			d.addf(l.Location, domain.WorkflowSeverityWarning, domain.WorkflowUnresolvedExpression,
				"the runner %s is only known during a run", short(l.Text))
		}
		for _, name := range names {
			lower := strings.ToLower(name)
			switch {
			case strings.HasPrefix(lower, "macos"), strings.HasPrefix(lower, "windows"):
				d.addf(l.Location, domain.WorkflowSeverityError, domain.WorkflowUnsupportedRunner,
					"Combine only has Linux runners: %s isn't supported", short(name))
			case !knownRunner.MatchString(lower):
				d.addf(l.Location, domain.WorkflowSeverityWarning, domain.WorkflowUnsupportedRunner,
					"Combine doesn't know the runner %s", short(name))
			}
		}
	}
}

// expand returns all texts that a text with expressions can become, as far as they
// come directly from the matrix. It reports false if some of them aren't known.
func expand(s string, m *domain.WorkflowMatrix) ([]string, bool) {
	const most = 256 // the most jobs of a matrix
	parts, err := split(s)
	if err != nil {
		return nil, true // was diagnosed
	}
	out, complete := []string{""}, true
	for _, p := range parts {
		texts := []string{p.text}
		if p.expression {
			e, err := parseExpression(p.text)
			if err != nil {
				return nil, true
			}
			if m == nil || !e.plain || strings.ToLower(e.references[0][0]) != "matrix" || len(e.references[0]) < 2 {
				return nil, false
			}
			var ok bool
			texts, ok = matrixTexts(m, e.references[0][1:])
			complete = complete && ok
		}
		var next []string
		for _, a := range out {
			for _, b := range texts {
				if len(next) == most {
					return next, false
				}
				next = append(next, a+b)
			}
		}
		out = next
	}
	return out, complete
}

// matrixTexts returns the values of a property of a matrix, such as "os".
func matrixTexts(m *domain.WorkflowMatrix, path []string) ([]string, bool) {
	complete := m.Dynamic.Text == ""
	const most = 10_000 // values to look at
	var out []string
	seen := map[string]bool{}
	looked := 0
	var collect func(v domain.WorkflowData, path []string)
	collect = func(v domain.WorkflowData, path []string) {
		if looked++; looked > most {
			complete = false
			return
		}
		if len(path) > 0 {
			for _, f := range v.Fields {
				if strings.EqualFold(f.Name, path[0]) {
					collect(f.WorkflowData, path[1:])
				}
			}
			if v.Kind == domain.WorkflowDataScalar && v.Scalar.Dynamic {
				complete = false
			}
			return
		}
		switch {
		case v.Kind == domain.WorkflowDataList:
			for _, i := range v.Items {
				collect(i, nil)
			}
		case v.Kind != domain.WorkflowDataScalar || v.Scalar.Dynamic:
			complete = false
		case !seen[v.Scalar.Text]:
			seen[v.Scalar.Text] = true
			out = append(out, v.Scalar.Text)
		}
	}
	if m.Expanded {
		for _, j := range m.Jobs {
			collect(domain.WorkflowData{Kind: domain.WorkflowDataObject, Fields: j.Values}, path)
		}
		return out, complete && len(out) > 0
	}
	for _, a := range m.Axes {
		if !strings.EqualFold(a.Name, path[0]) {
			continue
		}
		if a.Kind != domain.WorkflowDataList {
			complete = false
		}
		for _, v := range a.Items {
			collect(v, path[1:])
		}
	}
	for _, v := range m.Include {
		collect(v, path)
	}
	return out, complete && len(out) > 0
}

func (d *document) strategy(f field) *domain.WorkflowMatrix {
	m := &domain.WorkflowMatrix{Location: d.at(f.key)}
	var matrix *field
	for _, o := range d.fields(f.val, "strategy") {
		switch o.name {
		case "fail-fast":
			m.FailFast = d.value(o.val, inMatrix)
		case "max-parallel":
			m.MaxParallel = d.value(o.val, inMatrix)
		case "matrix":
			matrix = &o
			if isScalar(o.val) && !isNull(o.val) {
				m.Dynamic = d.value(o.val, inMatrix)
				if !m.Dynamic.Dynamic {
					d.failf(o.val, domain.WorkflowMalformed, "matrix must be a mapping")
				}
				continue
			}
			for _, a := range d.fields(o.val, "matrix") {
				v := d.data(a.val, inMatrix)
				if v.Kind != domain.WorkflowDataList && !v.Scalar.Dynamic {
					d.failf(a.key, domain.WorkflowMalformed, "%s of a matrix must be a list", short(a.name))
				}
				switch a.name {
				case "include", "exclude":
					items := v.Items
					if v.Kind == domain.WorkflowDataScalar {
						items = []domain.WorkflowData{v}
					}
					for i, item := range items {
						if item.Kind != domain.WorkflowDataObject && !item.Scalar.Dynamic {
							at := a.key
							if i < len(a.val.Content) {
								at = resolve(a.val.Content[i])
							}
							d.failf(at, domain.WorkflowMalformed, "an entry of %s must be a mapping", a.name)
						}
					}
					if a.name == "include" {
						m.Include = items
					} else {
						m.Exclude = items
					}
				default:
					m.Axes = append(m.Axes, domain.WorkflowField{Name: a.name, WorkflowData: v})
				}
			}
		default:
			d.unknown(o, "strategy")
		}
	}
	if matrix != nil {
		d.expandMatrix(*matrix, m)
	}
	return m
}

func (d *document) container(f field) domain.WorkflowContainer {
	c := domain.WorkflowContainer{Location: d.at(f.key)}
	if isScalar(f.val) {
		c.Image = d.value(f.val, inContainer)
	} else {
		for _, o := range d.fields(f.val, "a container") {
			switch o.name {
			case "image":
				c.Image = d.value(o.val, inContainer)
			case "env":
				c.Environment = d.variables(o.val, inContainerEnv)
			case "ports":
				c.Ports = d.values(d.list(o.val, "ports"), inContainer)
			case "volumes":
				c.Volumes = d.values(d.list(o.val, "volumes"), inContainer)
			case "options":
				c.Options = d.value(o.val, inContainer)
			case "credentials":
				d.unsupported(o, "a container")
			default:
				d.unknown(o, "a container")
			}
		}
	}
	if c.Image.Text == "" {
		d.failf(f.key, domain.WorkflowMalformed, "the container has no image")
	}
	return c
}

// steps reads the steps of a job, or of an action.
func (d *document) steps(n *yaml.Node, in, inIf place, action bool) []domain.WorkflowStep {
	var out []domain.WorkflowStep
	ids := map[string]bool{}
	for _, item := range d.list(n, "steps") {
		s := domain.WorkflowStep{Location: d.at(item)}
		var run bool
		for _, o := range d.fields(item, "a step") {
			switch o.name {
			case "id":
				s.ID = d.text(o.val, "the ID of a step")
				if !jobID.MatchString(s.ID) {
					d.failf(o.val, domain.WorkflowMalformed, "%s can't be the ID of a step", short(s.ID))
				}
				if ids[strings.ToLower(s.ID)] {
					d.failf(o.val, domain.WorkflowMalformed, "two steps have the ID %s", short(s.ID))
				}
				ids[strings.ToLower(s.ID)] = true
			case "name":
				s.Name = d.value(o.val, in)
			case "if":
				s.Condition = d.value(o.val, inIf)
			case "run":
				run = true
				s.Run = d.value(o.val, in)
			case "uses":
				s.Uses = d.reference(o.val)
			case "shell":
				s.Shell = d.value(o.val, in)
			case "working-directory":
				s.WorkingDirectory = d.value(o.val, in)
			case "with":
				s.Arguments = d.variables(o.val, in)
			case "env":
				s.Environment = d.variables(o.val, in)
			case "continue-on-error":
				s.ContinueOnError = d.value(o.val, in)
			case "timeout-minutes":
				if action {
					d.unknown(o, "a step of an action")
					continue
				}
				s.TimeoutMinutes = d.value(o.val, in)
			default:
				d.unknown(o, "a step")
			}
		}
		switch {
		case run == (s.Uses != nil):
			d.failf(item, domain.WorkflowMalformed, `a step must have either "run" or "uses"`)
		case run && s.Shell.Text == "" && action:
			d.failf(item, domain.WorkflowMalformed, `a step of an action with "run" must have a "shell"`)
		}
		out = append(out, s)
	}
	return out
}

// reference reads a "uses". Local ones are looked up later.
func (d *document) reference(n *yaml.Node) *domain.WorkflowReference {
	r := &domain.WorkflowReference{Text: d.text(n, "uses"), Location: d.at(n)}
	switch {
	case r.Text == ".", r.Text == "..", strings.HasPrefix(r.Text, "./"), strings.HasPrefix(r.Text, "../"):
		r.Kind = domain.WorkflowReferenceLocal
		return r
	case strings.HasPrefix(r.Text, "docker://"):
		r.Kind = domain.WorkflowReferenceContainer
		d.warnf(n, domain.WorkflowUnresolvedReference, "the image %s isn't in the repository", short(r.Text))
		return r
	}
	r.Kind = domain.WorkflowReferenceExternal
	name, version, _ := strings.Cut(r.Text, "@")
	owner, repo, _ := strings.Cut(name, "/")
	if owner == "" || repo == "" || strings.HasPrefix(repo, "/") || version == "" {
		d.failf(n, domain.WorkflowMalformed, `%s must be "./path", "docker://image" or "owner/repository@version"`, short(r.Text))
		return r
	}
	d.warnf(n, domain.WorkflowUnresolvedReference, "%s isn't in the repository", short(r.Text))
	return r
}

// artifacts returns what the two artifact actions in the steps are told to do.
func artifacts(steps []domain.WorkflowStep) []domain.WorkflowArtifact {
	var out []domain.WorkflowArtifact
	for _, s := range steps {
		if s.Uses == nil {
			continue
		}
		name, _, _ := strings.Cut(strings.ToLower(s.Uses.Text), "@")
		if name != "actions/upload-artifact" && name != "actions/download-artifact" {
			continue
		}
		a := domain.WorkflowArtifact{Fetch: name == "actions/download-artifact", Location: s.Location}
		for _, v := range s.Arguments {
			switch strings.ToLower(v.Name) {
			case "name":
				a.Name = v.WorkflowValue
			case "path":
				a.Paths = v.WorkflowValue
			}
		}
		out = append(out, a)
	}
	return out
}

// needs checks that the needs of the jobs exist and have no cycle.
func (d *document) needs(plan *domain.WorkflowPlan) {
	var ids []string
	jobs := map[string]*domain.WorkflowJob{}
	for i := range plan.Jobs {
		ids = append(ids, plan.Jobs[i].ID)
		jobs[plan.Jobs[i].ID] = &plan.Jobs[i]
	}
	for _, id := range ids {
		for _, n := range jobs[id].Needs {
			if jobs[n.Job] == nil {
				d.addf(n.Location, domain.WorkflowSeverityError, domain.WorkflowUnknownNeed, "the job %s needs %s, which doesn't exist", short(id), short(n.Job))
			}
		}
	}
	cycles := domain.FindWorkflowCycles(ids, func(id string) []string {
		var out []string
		for _, n := range jobs[id].Needs {
			out = append(out, n.Job)
		}
		return out
	})
	for _, c := range cycles {
		first := jobs[c[0]]
		i := slices.IndexFunc(first.Needs, func(n domain.WorkflowNeed) bool { return n.Job == c[1%len(c)] })
		d.addf(first.Needs[i].Location, domain.WorkflowSeverityError, domain.WorkflowNeedsCycle, "the jobs need each other: %s", cycleText(c))
	}
}

// cycleText shows a cycle, without its middle if it is long.
func cycleText(c []string) string {
	const most = 10
	names := slices.Clone(c)
	if len(names) > most {
		names = append(append(names[:most/2:most/2], "…"), c[len(c)-most/2:]...)
	}
	names = append(names, c[0])
	return strings.Join(names, " → ")
}
