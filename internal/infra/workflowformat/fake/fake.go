// Package fake is a domain.WorkflowFormat for tests, with a syntax of its own. A file
// ending in ".pipeline" has one instruction on each line:
//
//	on push main       start for pushes to a branch
//	on manual          start by hand
//	on call            let other pipelines call this one
//	job test build     a job, and the jobs that it needs
//	runner linux       where the last job runs
//	call x.pipeline    the last job calls a pipeline
//	run make           a step of the last job
//	uses ./tool.action a step with an action, or an external one without "./"
//	repeat 1000        the last job has all its steps this many times
//
// Files ending in ".action" are actions, and OWNERS has the code owners. All of them
// are in the root.
package fake

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Format implements domain.WorkflowFormat.
type Format struct{}

var _ domain.WorkflowFormat = Format{}

// Name implements domain.WorkflowFormat.
func (Format) Name() string { return "fake" }

type reading struct {
	set    *domain.WorkflowSet
	limits domain.WorkflowLimits
}

func (r *reading) failf(at domain.WorkflowLocation, code domain.WorkflowDiagnosticCode, format string, args ...any) {
	r.reportf(at, domain.WorkflowSeverityError, code, format, args...)
}

func (r *reading) reportf(at domain.WorkflowLocation, severity domain.WorkflowSeverity, code domain.WorkflowDiagnosticCode, format string, args ...any) {
	n := len(r.set.Diagnostics)
	if n >= r.limits.MaxDiagnostics {
		return
	}
	d := domain.WorkflowDiagnostic{WorkflowLocation: at, Severity: severity, Code: code, Message: fmt.Sprintf(format, args...)}
	if n == r.limits.MaxDiagnostics-1 {
		d.Severity, d.Code, d.Message = domain.WorkflowSeverityError, domain.WorkflowDiagnosticsIncomplete, "there are more diagnostics"
	}
	r.set.Diagnostics = append(r.set.Diagnostics, d)
}

// Read implements domain.WorkflowFormat.
func (Format) Read(ctx context.Context, tree domain.WorkflowCommitTree, limits domain.WorkflowLimits) (*domain.WorkflowSet, error) {
	r := &reading{set: &domain.WorkflowSet{Commit: tree.Commit()}, limits: limits.OrDefaults()}
	reader := domain.NewWorkflowTreeReader(tree, limits)
	entries, err := reader.List(ctx, "")
	if errors.Is(err, domain.ErrWorkflowLimit) {
		r.failf(domain.WorkflowLocation{Path: "."}, domain.WorkflowLimitExceeded, "%v", err)
	} else if err != nil {
		return nil, err
	}
	for _, e := range entries {
		ext := path.Ext(e.Path)
		if ext != ".pipeline" && ext != ".action" && e.Path != "OWNERS" {
			continue
		}
		at := domain.WorkflowLocation{Path: e.Path}
		if !e.Mode.Regular() {
			r.failf(at, domain.WorkflowUnsupportedFileMode, "the mode is %s", e.Mode)
			continue
		}
		f, err := reader.Read(ctx, e)
		if errors.Is(err, domain.ErrWorkflowLimit) {
			r.failf(at, domain.WorkflowLimitExceeded, "%v", err)
			continue
		}
		if err != nil {
			return nil, err
		}
		switch ext {
		case ".pipeline":
			if p, ok := r.plan(f); ok {
				r.set.Plans = append(r.set.Plans, p)
			}
		case ".action":
			r.set.Actions = append(r.set.Actions, domain.WorkflowLocalAction{Path: f.Path, Name: f.Path, Kind: domain.WorkflowActionScript, Location: at})
			r.store(domain.RepoAutomationLocalAction, f)
		default:
			r.store(domain.RepoAutomationCodeOwners, f)
		}
	}
	r.resolve()
	slices.SortStableFunc(r.set.Diagnostics, func(a, b domain.WorkflowDiagnostic) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Column, b.Column))
	})
	return r.set, nil
}

func (r *reading) store(kind domain.RepoAutomationKind, f domain.WorkflowFile) {
	r.set.Inventory.Files = append(r.set.Inventory.Files, domain.RepoAutomationFile{Kind: kind, WorkflowFile: f})
}

func (r *reading) plan(f domain.WorkflowFile) (domain.WorkflowPlan, bool) {
	p := domain.WorkflowPlan{WorkflowFile: f, Name: f.Path}
	steps := 0
	for i, line := range strings.Split(string(f.Raw), "\n") {
		words := strings.Fields(line)
		if len(words) == 0 {
			continue
		}
		at := domain.WorkflowLocation{Path: f.Path, Line: i + 1, Column: strings.Index(line, words[0]) + 1}
		args := words[1:]
		text := domain.WorkflowValue{Text: strings.Join(args, " "), Location: at}
		if len(args) == 0 {
			r.failf(at, domain.WorkflowMalformed, "%q has no value", words[0])
			continue
		}
		var job *domain.WorkflowJob
		if len(p.Jobs) > 0 {
			job = &p.Jobs[len(p.Jobs)-1]
		}
		switch words[0] {
		case "on":
			t := domain.WorkflowTrigger{Event: domain.WorkflowEventKind(args[0]), Name: args[0], Location: at}
			t.Branches.Include = args[1:]
			p.Triggers = append(p.Triggers, t)
			continue
		case "job":
			j := domain.WorkflowJob{ID: args[0], Location: at}
			for _, n := range args[1:] {
				j.Needs = append(j.Needs, domain.WorkflowNeed{Job: n, Location: at})
			}
			p.Jobs = append(p.Jobs, j)
			continue
		case "runner", "call", "run", "uses", "repeat":
			if job == nil {
				r.failf(at, domain.WorkflowMalformed, "%q must be in a job", words[0])
				continue
			}
		default:
			r.failf(at, domain.WorkflowUnknownKey, "unknown instruction %q", words[0])
			continue
		}
		switch words[0] {
		case "runner":
			job.Runner = domain.WorkflowRunner{Labels: []domain.WorkflowValue{text}, Location: at}
			if text.Text != "linux" {
				r.failf(at, domain.WorkflowUnsupportedRunner, "the runner %q isn't supported", text.Text)
			}
		case "call":
			job.Calls = &domain.WorkflowReference{Kind: domain.WorkflowReferenceLocal, Text: text.Text, Location: at}
		case "run":
			job.Steps = append(job.Steps, domain.WorkflowStep{Run: text, Location: at})
			steps++
		case "uses":
			ref := &domain.WorkflowReference{Kind: domain.WorkflowReferenceLocal, Text: text.Text, Location: at}
			if !strings.HasPrefix(text.Text, "./") {
				ref.Kind = domain.WorkflowReferenceExternal
				r.reportf(at, domain.WorkflowSeverityWarning, domain.WorkflowUnresolvedReference, "%q isn't in the repository", text.Text)
			}
			job.Steps = append(job.Steps, domain.WorkflowStep{Uses: ref, Location: at})
			steps++
		case "repeat":
			n, err := strconv.Atoi(args[0])
			if err != nil || n < 1 {
				r.failf(at, domain.WorkflowMalformed, "%q isn't a number of times", args[0])
				continue
			}
			before := len(job.Steps)
			if before > 0 && n > r.limits.MaxExpandedNodes/before || steps-before+n*before > r.limits.MaxExpandedNodes {
				r.failf(at, domain.WorkflowExcessiveExpansion, "there are more than %d steps", r.limits.MaxExpandedNodes)
				return p, false
			}
			job.Steps = slices.Repeat(job.Steps, n)
			steps += len(job.Steps) - before
		}
	}
	return p, true
}

func (r *reading) resolve() {
	plans := map[string]*domain.WorkflowPlan{}
	var names []string
	for i := range r.set.Plans {
		plans[r.set.Plans[i].Path] = &r.set.Plans[i]
		names = append(names, r.set.Plans[i].Path)
	}
	calls := map[string][]string{}
	for _, name := range names {
		p := plans[name]
		needs := map[string][]string{}
		var jobs []string
		for i := range p.Jobs {
			j := &p.Jobs[i]
			jobs = append(jobs, j.ID)
			for _, n := range j.Needs {
				needs[j.ID] = append(needs[j.ID], n.Job)
				if p.Job(n.Job) == nil {
					r.failf(n.Location, domain.WorkflowUnknownNeed, "there is no job %q", n.Job)
				}
			}
			if c := j.Calls; c != nil {
				if plans[c.Text] == nil {
					r.failf(c.Location, domain.WorkflowMissingReference, "there is no pipeline %q", c.Text)
				} else {
					c.Path = c.Text
					calls[name] = append(calls[name], c.Path)
				}
			}
			for _, s := range j.Steps {
				if s.Uses == nil || s.Uses.Kind != domain.WorkflowReferenceLocal {
					continue
				}
				file, ok := domain.CleanWorkflowPath("", s.Uses.Text)
				if !ok || !slices.ContainsFunc(r.set.Actions, func(a domain.WorkflowLocalAction) bool { return a.Path == file }) {
					r.failf(s.Uses.Location, domain.WorkflowMissingReference, "there is no action %q", s.Uses.Text)
					continue
				}
				s.Uses.Path = file
			}
		}
		for _, c := range domain.FindWorkflowCycles(jobs, func(id string) []string { return needs[id] }) {
			r.failf(p.Job(c[0]).Location, domain.WorkflowNeedsCycle, "the jobs need each other: %v", c)
		}
	}
	for _, c := range domain.FindWorkflowCycles(names, func(name string) []string { return calls[name] }) {
		for _, j := range plans[c[0]].Jobs {
			if j.Calls != nil && j.Calls.Path == c[1%len(c)] {
				r.failf(j.Calls.Location, domain.WorkflowCallCycle, "the pipelines call each other: %v", c)
				break
			}
		}
	}
}

// Match implements domain.WorkflowFormat.
func (Format) Match(plan *domain.WorkflowPlan, event domain.WorkflowEvent) domain.WorkflowMatch {
	if plan == nil {
		return domain.WorkflowMatch{}
	}
	for i := range plan.Triggers {
		t := &plan.Triggers[i]
		if t.Event == event.Kind && (t.Branches.Empty() || slices.Contains(t.Branches.Include, event.Branch)) {
			return domain.WorkflowMatch{Matched: true, Trigger: t}
		}
	}
	return domain.WorkflowMatch{}
}
