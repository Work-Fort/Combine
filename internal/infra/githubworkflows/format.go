// Package githubworkflows reads GitHub's workflow files and the other files that GitHub
// uses to automate a repository. It reads them only from the tree of a commit, offline,
// so it works the same for repositories that have nothing to do with GitHub.
package githubworkflows

import (
	"context"
	"errors"
	"path"
	"slices"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	githubDir    = ".github"
	workflowsDir = githubDir + "/workflows"
	actionsDir   = githubDir + "/actions"
)

// Format implements domain.WorkflowFormat for GitHub's files.
type Format struct{}

var _ domain.WorkflowFormat = (*Format)(nil)

// New returns the format.
func New() *Format { return &Format{} }

// Name implements domain.WorkflowFormat.
func (*Format) Name() string { return "github" }

// Read implements domain.WorkflowFormat.
func (*Format) Read(ctx context.Context, tree domain.WorkflowCommitTree, limits domain.WorkflowLimits) (*domain.WorkflowSet, error) {
	limits = limits.OrDefaults()
	s := &scan{
		diagnostics: newDiagnostics(limits.MaxDiagnostics),
		tree:        domain.NewWorkflowTreeReader(tree, limits),
		limits:      limits,
		plans:       map[string]*domain.WorkflowPlan{},
		actions:     map[string]*domain.WorkflowLocalAction{},
		looked:      map[string]string{},
		stored:      map[string]bool{},
	}
	for _, step := range []func(context.Context) error{s.readWorkflows, s.readInventory, s.readActions, s.resolveAll} {
		if err := step(ctx); err != nil {
			return nil, err
		}
	}
	s.callCycles()
	out := &domain.WorkflowSet{Commit: tree.Commit(), Inventory: domain.RepoAutomationInventory{Files: s.inventory}}
	for _, name := range sortedKeys(s.plans) {
		out.Plans = append(out.Plans, *s.plans[name])
	}
	for _, name := range sortedKeys(s.actions) {
		out.Actions = append(out.Actions, *s.actions[name])
	}
	slices.SortFunc(out.Inventory.Files, func(a, b domain.RepoAutomationFile) int { return strings.Compare(a.Path, b.Path) })
	out.Diagnostics = s.sorted()
	return out, nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// scan is one Read.
type scan struct {
	*diagnostics
	tree   *domain.WorkflowTreeReader
	limits domain.WorkflowLimits
	// plans and actions are by the path of their file.
	plans   map[string]*domain.WorkflowPlan
	actions map[string]*domain.WorkflowLocalAction
	// workflows are all files that would be workflows, also those that are broken.
	workflows []string
	// looked has the file of each directory that was looked at for an action, or ""
	// if it has none. queue are the actions whose steps weren't resolved yet.
	looked    map[string]string
	queue     []*domain.WorkflowLocalAction
	inventory []domain.RepoAutomationFile
	stored    map[string]bool
}

// list returns a directory. If there is too much, that is a diagnostic.
func (s *scan) list(ctx context.Context, dir string) ([]domain.WorkflowTreeEntry, error) {
	entries, err := s.tree.List(ctx, dir)
	if errors.Is(err, domain.ErrWorkflowLimit) {
		if dir == "" {
			dir = "."
		}
		s.addf(domain.WorkflowLocation{Path: dir}, domain.WorkflowSeverityError, domain.WorkflowLimitExceeded, "the directory was not read: %v", err)
		return nil, nil
	}
	return entries, err
}

// read returns a file. It reports false, with a diagnostic, if it can't be used.
func (s *scan) read(ctx context.Context, e domain.WorkflowTreeEntry) (domain.WorkflowFile, bool, error) {
	at := domain.WorkflowLocation{Path: e.Path}
	if !e.Mode.Regular() {
		s.addf(at, domain.WorkflowSeverityError, domain.WorkflowUnsupportedFileMode, "the file was not read, because its mode is %s", e.Mode)
		return domain.WorkflowFile{}, false, nil
	}
	f, err := s.tree.Read(ctx, e)
	if errors.Is(err, domain.ErrWorkflowLimit) {
		s.addf(at, domain.WorkflowSeverityError, domain.WorkflowLimitExceeded, "the file was not read: %v", err)
		return domain.WorkflowFile{}, false, nil
	}
	return f, err == nil, err
}

func (s *scan) readWorkflows(ctx context.Context) error {
	entries, err := s.list(ctx, workflowsDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if ext := path.Ext(e.Path); e.Mode == domain.GitModeDirectory || ext != ".yml" && ext != ".yaml" {
			s.addf(domain.WorkflowLocation{Path: e.Path}, domain.WorkflowSeverityInfo, domain.WorkflowIgnoredFile,
				"only .yml and .yaml files directly in %s are workflows", workflowsDir)
			continue
		}
		s.workflows = append(s.workflows, e.Path)
		f, ok, err := s.read(ctx, e)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if plan := newDocument(s.diagnostics, f).workflow(s.limits); plan != nil {
			s.plans[e.Path] = plan
		}
	}
	return nil
}

// store reads a file into the inventory.
func (s *scan) store(ctx context.Context, kind domain.RepoAutomationKind, e domain.WorkflowTreeEntry) (domain.WorkflowFile, bool, error) {
	if s.stored[e.Path] {
		return domain.WorkflowFile{}, false, nil
	}
	s.stored[e.Path] = true
	f, ok, err := s.read(ctx, e)
	if ok {
		s.inventory = append(s.inventory, domain.RepoAutomationFile{Kind: kind, WorkflowFile: f})
	}
	return f, ok, err
}

// readInventory finds the files that aren't workflows, in the three directories where
// GitHub looks for them.
func (s *scan) readInventory(ctx context.Context) error {
	for _, dir := range []string{githubDir, "", "docs"} {
		entries, err := s.list(ctx, dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			kind := inventoryKind(dir, path.Base(e.Path))
			if kind == "" {
				continue
			}
			files := []domain.WorkflowTreeEntry{e}
			if e.Mode == domain.GitModeDirectory {
				if kind != domain.RepoAutomationIssueTemplate && kind != domain.RepoAutomationPullRequestTemplate {
					continue
				}
				if files, err = s.list(ctx, e.Path); err != nil {
					return err
				}
			}
			for _, f := range files {
				if f.Mode == domain.GitModeDirectory {
					s.addf(domain.WorkflowLocation{Path: f.Path}, domain.WorkflowSeverityInfo, domain.WorkflowIgnoredFile, "templates can't be in a directory of their own")
					continue
				}
				if _, _, err := s.store(ctx, kind, f); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func inventoryKind(dir, name string) domain.RepoAutomationKind {
	upper := strings.ToUpper(name)
	stem, _, _ := strings.Cut(upper, ".")
	switch {
	case name == "CODEOWNERS":
		return domain.RepoAutomationCodeOwners
	case dir == githubDir && (name == "dependabot.yml" || name == "dependabot.yaml"):
		return domain.RepoAutomationDependencyUpdates
	case stem == "ISSUE_TEMPLATE":
		return domain.RepoAutomationIssueTemplate
	case strings.HasPrefix(upper, "PULL_REQUEST_TEMPLATE"):
		return domain.RepoAutomationPullRequestTemplate
	}
	return ""
}

// readActions finds the actions in .github/actions, also those that nothing uses.
func (s *scan) readActions(ctx context.Context) error {
	dirs := []string{actionsDir}
	for len(dirs) > 0 {
		dir := dirs[0]
		dirs = dirs[1:]
		entries, err := s.list(ctx, dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			switch path.Base(e.Path) {
			case "action.yml", "action.yaml":
				if _, err := s.findAction(ctx, dir); err != nil {
					return err
				}
			}
			if e.Mode == domain.GitModeDirectory {
				dirs = append(dirs, e.Path)
			}
		}
	}
	return nil
}

// findAction reads the action in a directory and returns the path of its file, or "" if
// there is none.
func (s *scan) findAction(ctx context.Context, dir string) (string, error) {
	if file, ok := s.looked[dir]; ok {
		return file, nil
	}
	s.looked[dir] = ""
	for _, name := range []string{"action.yml", "action.yaml", "Dockerfile"} {
		e, err := s.tree.Entry(ctx, path.Join(dir, name))
		if errors.Is(err, domain.ErrFileNotFound) || err == nil && e.Mode == domain.GitModeDirectory {
			continue
		}
		if err != nil {
			return "", err
		}
		if s.looked[dir] != "" {
			// GitHub takes the first of them.
			if name != "Dockerfile" {
				s.addf(domain.WorkflowLocation{Path: e.Path}, domain.WorkflowSeverityInfo, domain.WorkflowIgnoredFile, "%s is used instead", s.looked[dir])
			}
			continue
		}
		s.looked[dir] = e.Path
		f, ok, err := s.store(ctx, domain.RepoAutomationLocalAction, e)
		if err != nil {
			return "", err
		}
		if !ok {
			continue
		}
		var a *domain.WorkflowLocalAction
		if name == "Dockerfile" {
			at := domain.WorkflowLocation{Path: e.Path, Line: 1, Column: 1}
			a = &domain.WorkflowLocalAction{Path: e.Path, Kind: domain.WorkflowActionContainer, Runtime: domain.WorkflowValue{Text: name, Location: at}, Location: at}
		} else {
			a = newDocument(s.diagnostics, f).action(s.limits)
		}
		if a != nil {
			s.actions[e.Path] = a
			s.queue = append(s.queue, a)
		}
	}
	return s.looked[dir], nil
}

// resolveAll looks up all local references, also those in the actions that it finds.
func (s *scan) resolveAll(ctx context.Context) error {
	for _, name := range sortedKeys(s.plans) {
		plan := s.plans[name]
		for i := range plan.Jobs {
			if c := plan.Jobs[i].Calls; c != nil {
				s.resolveCall(&plan.Jobs[i])
			}
			if err := s.resolveSteps(ctx, plan.Jobs[i].Steps); err != nil {
				return err
			}
		}
	}
	for len(s.queue) > 0 {
		a := s.queue[0]
		s.queue = s.queue[1:]
		if err := s.resolveSteps(ctx, a.Steps); err != nil {
			return err
		}
		if err := s.checkFiles(ctx, a); err != nil {
			return err
		}
	}
	return nil
}

func (s *scan) missing(r *domain.WorkflowReference, why string) {
	s.addf(r.Location, domain.WorkflowSeverityError, domain.WorkflowMissingReference, "%s %s", short(r.Text), why)
}

func (s *scan) resolveCall(j *domain.WorkflowJob) {
	r := j.Calls
	switch r.Kind {
	case domain.WorkflowReferenceContainer:
		s.addf(r.Location, domain.WorkflowSeverityError, domain.WorkflowMalformed, "a job can only call a workflow")
	case domain.WorkflowReferenceLocal:
		name, ok := domain.CleanWorkflowPath("", r.Text)
		if !ok || !slices.Contains(s.workflows, name) {
			s.missing(r, "isn't a workflow in "+workflowsDir)
			return
		}
		r.Path = name
		plan := s.plans[name]
		if plan == nil {
			s.missing(r, "can't be used, because its file is broken")
			return
		}
		i := slices.IndexFunc(plan.Triggers, func(t domain.WorkflowTrigger) bool { return t.Event == domain.WorkflowEventCall })
		if i < 0 {
			s.addf(r.Location, domain.WorkflowSeverityError, domain.WorkflowMalformed, "%s can't be called, because it has no workflow_call trigger", short(r.Text))
			return
		}
		s.checkInputs(r, j.Arguments, plan.Triggers[i].Inputs, domain.WorkflowSeverityError)
	}
}

func (s *scan) resolveSteps(ctx context.Context, steps []domain.WorkflowStep) error {
	for i := range steps {
		r := steps[i].Uses
		if r == nil || r.Kind != domain.WorkflowReferenceLocal {
			continue
		}
		dir, ok := domain.CleanWorkflowPath("", r.Text)
		if !ok {
			s.missing(r, "is outside of the repository")
			continue
		}
		file, err := s.findAction(ctx, dir)
		if err != nil {
			return err
		}
		if file == "" {
			s.missing(r, "has no action.yml, action.yaml or Dockerfile")
			continue
		}
		r.Path = file
		a := s.actions[file]
		if a == nil {
			s.missing(r, "can't be used, because its file is broken")
			continue
		}
		inputs := a.Inputs
		if a.Kind == domain.WorkflowActionContainer {
			// Every container action has these two.
			inputs = append(slices.Clone(inputs), domain.WorkflowInput{Name: "args"}, domain.WorkflowInput{Name: "entrypoint"})
		}
		// GitHub runs an action also if its inputs are wrong.
		s.checkInputs(r, steps[i].Arguments, inputs, domain.WorkflowSeverityWarning)
	}
	return nil
}

// checkFiles checks that the files that an action runs are there. They may also come
// from an earlier step of the job, so it is only a warning if they aren't.
func (s *scan) checkFiles(ctx context.Context, a *domain.WorkflowLocalAction) error {
	var files []domain.WorkflowValue
	switch a.Kind {
	case domain.WorkflowActionScript:
		for _, e := range a.Entrypoints {
			files = append(files, e.WorkflowValue)
		}
	case domain.WorkflowActionContainer:
		if !strings.HasPrefix(a.Runtime.Text, "docker://") {
			files = append(files, a.Runtime)
		}
	}
	for _, f := range files {
		if f.Text == "" {
			continue
		}
		name, ok := domain.CleanWorkflowPath(path.Dir(a.Path), f.Text)
		if ok {
			_, err := s.tree.Entry(ctx, name)
			if err == nil {
				continue
			}
			if !errors.Is(err, domain.ErrFileNotFound) {
				return err
			}
		}
		s.addf(f.Location, domain.WorkflowSeverityWarning, domain.WorkflowMissingReference, "the action runs %s, which isn't in the repository", short(f.Text))
	}
	return nil
}

// callCycles finds workflows and actions that end up using themselves.
func (s *scan) callCycles() {
	refs := map[string][]*domain.WorkflowReference{}
	add := func(from string, r *domain.WorkflowReference) {
		if r != nil && r.Path != "" {
			refs[from] = append(refs[from], r)
		}
	}
	nodes := append(sortedKeys(s.plans), sortedKeys(s.actions)...)
	for name, p := range s.plans {
		for _, j := range p.Jobs {
			add(name, j.Calls)
		}
	}
	for name, a := range s.actions {
		for _, step := range a.Steps {
			add(name, step.Uses)
		}
	}
	cycles := domain.FindWorkflowCycles(nodes, func(name string) []string {
		var out []string
		for _, r := range refs[name] {
			out = append(out, r.Path)
		}
		return out
	})
	for _, c := range cycles {
		for _, r := range refs[c[0]] {
			if r.Path == c[1%len(c)] {
				s.addf(r.Location, domain.WorkflowSeverityError, domain.WorkflowCallCycle, "the files call each other: %s", cycleText(c))
				break
			}
		}
	}
}
