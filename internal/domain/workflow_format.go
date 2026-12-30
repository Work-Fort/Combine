package domain

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
)

// The workflow format port reads the automation files of one commit: the pipelines
// that somebody could run, and the files that only configure the repository. It is
// offline and read-only. It runs nothing, and it is not the Forge port: it works the
// same for a repository without any remote. See docs/2026-12-30-workflow-format-port.md.

// WorkflowFormat reads the workflow files of one provider's syntax.
type WorkflowFormat interface {
	// Name is the format's short name, for logs and settings.
	Name() string
	// Read returns everything that the format knows in a commit. Whatever is wrong
	// with the files is a diagnostic. An error means that the tree could not be read
	// or that ctx ended. It reads the tree only within the limits.
	Read(ctx context.Context, tree WorkflowCommitTree, limits WorkflowLimits) (*WorkflowSet, error)
	// Match reports whether an event starts a plan that Read returned. It evaluates
	// the triggers only, not the conditions of jobs.
	Match(plan *WorkflowPlan, event WorkflowEvent) WorkflowMatch
}

// GitFileMode is the mode of an entry in a Git tree.
type GitFileMode uint32

// The modes that Git stores.
const (
	GitModeDirectory  GitFileMode = 0o040000
	GitModeFile       GitFileMode = 0o100644
	GitModeExecutable GitFileMode = 0o100755
	GitModeSymlink    GitFileMode = 0o120000
	GitModeSubmodule  GitFileMode = 0o160000
)

// Regular reports whether the entry is a file with content of its own. That includes
// modes such as 0100664 in old commits.
func (m GitFileMode) Regular() bool { return m&0o170000 == 0o100000 }

// String is the mode as Git writes it, with six digits.
func (m GitFileMode) String() string { return fmt.Sprintf("%06o", uint32(m)) }

// WorkflowTreeEntry is one entry of a commit's tree.
type WorkflowTreeEntry struct {
	// Path is relative to the root of the repository, with slashes.
	Path string
	Mode GitFileMode
	// Size is the blob's size in bytes, and 0 for anything but a blob.
	Size int64
}

// WorkflowCommitTree is the tree of one commit, which never changes. Workflow formats
// see a repository only through it.
type WorkflowCommitTree interface {
	// Commit is the full ID of the commit.
	Commit() string
	// Entry returns the entry at a path, without following symbolic links. It returns
	// ErrFileNotFound if there is none.
	Entry(ctx context.Context, path string) (WorkflowTreeEntry, error)
	// List returns the direct entries of a directory, "" for the root, sorted by path.
	// It returns ErrFileNotFound if there is no such directory, and
	// ErrWorkflowLimit if there are more than limit entries.
	List(ctx context.Context, dir string, limit int) ([]WorkflowTreeEntry, error)
	// ReadBlob returns the unchanged bytes of a file. It returns ErrWorkflowLimit,
	// without loading the rest, if there are more than limit.
	ReadBlob(ctx context.Context, path string, limit int64) ([]byte, error)
}

// ErrWorkflowLimit is returned when a commit has more than the WorkflowLimits allow.
var ErrWorkflowLimit = errors.New("workflow limit exceeded")

// WorkflowLimits bound the work that the files of a commit can cause.
type WorkflowLimits struct {
	// MaxBlobBytes is the most for one file, and MaxTotalBytes for all of them.
	MaxBlobBytes, MaxTotalBytes int64
	// MaxFiles is the most files to read, and MaxEntries the most directory entries
	// to list.
	MaxFiles, MaxEntries int
	// MaxAliasDepth is how deep references inside one file may be nested, and
	// MaxDepth how deep its values may be.
	MaxAliasDepth, MaxDepth int
	// MaxExpandedNodes and MaxExpandedBytes are the most values, and bytes of text, in
	// one file once all references inside it are expanded.
	MaxExpandedNodes int
	MaxExpandedBytes int64
	// MaxMatrixJobs is the most jobs that one matrix may make.
	MaxMatrixJobs int
	// MaxDiagnostics is the most diagnostics of a commit. The last one says so if
	// there would be more.
	MaxDiagnostics int
}

// DefaultWorkflowLimits returns limits that are far above what real repositories have.
func DefaultWorkflowLimits() WorkflowLimits {
	return WorkflowLimits{
		MaxBlobBytes:     512 << 10,
		MaxTotalBytes:    8 << 20,
		MaxFiles:         500,
		MaxEntries:       10_000,
		MaxAliasDepth:    8,
		MaxDepth:         64,
		MaxExpandedNodes: 50_000,
		MaxExpandedBytes: 4 << 20,
		MaxMatrixJobs:    256,
		MaxDiagnostics:   1_000,
	}
}

// OrDefaults replaces every limit that isn't positive with its default, so that no
// limit can be switched off.
func (l WorkflowLimits) OrDefaults() WorkflowLimits {
	d := DefaultWorkflowLimits()
	return WorkflowLimits{
		MaxBlobBytes:     positiveOr(l.MaxBlobBytes, d.MaxBlobBytes),
		MaxTotalBytes:    positiveOr(l.MaxTotalBytes, d.MaxTotalBytes),
		MaxFiles:         positiveOr(l.MaxFiles, d.MaxFiles),
		MaxEntries:       positiveOr(l.MaxEntries, d.MaxEntries),
		MaxAliasDepth:    positiveOr(l.MaxAliasDepth, d.MaxAliasDepth),
		MaxDepth:         positiveOr(l.MaxDepth, d.MaxDepth),
		MaxExpandedNodes: positiveOr(l.MaxExpandedNodes, d.MaxExpandedNodes),
		MaxExpandedBytes: positiveOr(l.MaxExpandedBytes, d.MaxExpandedBytes),
		MaxMatrixJobs:    positiveOr(l.MaxMatrixJobs, d.MaxMatrixJobs),
		MaxDiagnostics:   positiveOr(l.MaxDiagnostics, d.MaxDiagnostics),
	}
}

func positiveOr[T int | int64](v, fallback T) T {
	if v > 0 {
		return v
	}
	return fallback
}

// WorkflowTreeReader reads a tree and enforces the limits on files, bytes and entries
// for everything that is read through it. Use one for each WorkflowFormat.Read.
type WorkflowTreeReader struct {
	tree    WorkflowCommitTree
	limits  WorkflowLimits
	files   int
	entries int
	bytes   int64
}

// NewWorkflowTreeReader returns a reader that hasn't used any of the limits.
func NewWorkflowTreeReader(tree WorkflowCommitTree, limits WorkflowLimits) *WorkflowTreeReader {
	return &WorkflowTreeReader{tree: tree, limits: limits.OrDefaults()}
}

// Entry returns the entry at a path, or ErrFileNotFound.
func (r *WorkflowTreeReader) Entry(ctx context.Context, name string) (WorkflowTreeEntry, error) {
	if err := ctx.Err(); err != nil {
		return WorkflowTreeEntry{}, err
	}
	return r.tree.Entry(ctx, name)
}

// List returns the direct entries of a directory. A missing directory is empty.
func (r *WorkflowTreeReader) List(ctx context.Context, dir string) ([]WorkflowTreeEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	left := r.limits.MaxEntries - r.entries
	if left <= 0 {
		return nil, fmt.Errorf("%w: more than %d directory entries", ErrWorkflowLimit, r.limits.MaxEntries)
	}
	entries, err := r.tree.List(ctx, dir, left)
	if errors.Is(err, ErrFileNotFound) {
		return nil, nil
	}
	if errors.Is(err, ErrWorkflowLimit) || err == nil && len(entries) > left {
		return nil, fmt.Errorf("%w: more than %d directory entries", ErrWorkflowLimit, r.limits.MaxEntries)
	}
	if err != nil {
		return nil, err
	}
	r.entries += len(entries)
	return entries, nil
}

// Read returns the file of an entry. An error that is ErrWorkflowLimit says which
// limit it was.
func (r *WorkflowTreeReader) Read(ctx context.Context, e WorkflowTreeEntry) (WorkflowFile, error) {
	if err := ctx.Err(); err != nil {
		return WorkflowFile{}, err
	}
	if r.files >= r.limits.MaxFiles {
		return WorkflowFile{}, fmt.Errorf("%w: more than %d files", ErrWorkflowLimit, r.limits.MaxFiles)
	}
	tooLarge := fmt.Errorf("%w: the file has more than %d bytes", ErrWorkflowLimit, r.limits.MaxBlobBytes)
	limit := r.limits.MaxBlobBytes
	if left := r.limits.MaxTotalBytes - r.bytes; left < limit {
		limit = left
		if e.Size <= r.limits.MaxBlobBytes {
			tooLarge = fmt.Errorf("%w: the files have more than %d bytes in total", ErrWorkflowLimit, r.limits.MaxTotalBytes)
		}
	}
	if e.Size > limit {
		return WorkflowFile{}, tooLarge
	}
	raw, err := r.tree.ReadBlob(ctx, e.Path, limit)
	if errors.Is(err, ErrWorkflowLimit) || err == nil && int64(len(raw)) > limit {
		return WorkflowFile{}, tooLarge
	}
	if err != nil {
		return WorkflowFile{}, err
	}
	r.files++
	r.bytes += int64(len(raw))
	return WorkflowFile{Path: e.Path, Mode: e.Mode, Raw: raw}, nil
}

// WorkflowFile is a file as it is in the commit.
type WorkflowFile struct {
	Path string
	Mode GitFileMode
	// Raw has the unchanged bytes.
	Raw []byte
}

// WorkflowSet is what a format found in a commit.
type WorkflowSet struct {
	Commit string
	// Plans are the pipelines that can run, sorted by path. A file that can't be
	// parsed at all has diagnostics but no plan.
	Plans []WorkflowPlan
	// Actions are the parsed reusable steps in the repository, sorted by path.
	Actions []WorkflowLocalAction
	// Inventory has the files that are not pipelines.
	Inventory RepoAutomationInventory
	// Diagnostics are sorted by path, line and column.
	Diagnostics []WorkflowDiagnostic
}

// RepoAutomationKind says what a file of the inventory is for.
type RepoAutomationKind string

// The kinds of repository automation.
const (
	RepoAutomationCodeOwners          RepoAutomationKind = "code_owners"
	RepoAutomationIssueTemplate       RepoAutomationKind = "issue_template"
	RepoAutomationPullRequestTemplate RepoAutomationKind = "pull_request_template"
	RepoAutomationDependencyUpdates   RepoAutomationKind = "dependency_updates"
	RepoAutomationLocalAction         RepoAutomationKind = "local_action"
)

// RepoAutomationInventory lists files that configure the repository or are used by
// pipelines, but can't run by themselves.
type RepoAutomationInventory struct {
	// Files are sorted by path.
	Files []RepoAutomationFile
}

// RepoAutomationFile is one file of the inventory.
type RepoAutomationFile struct {
	Kind RepoAutomationKind
	WorkflowFile
}

// WorkflowSeverity says how much a diagnostic matters.
type WorkflowSeverity string

// The severities.
const (
	// WorkflowSeverityError means that the file is wrong, or asks for something that
	// Combine doesn't support, so that it must not run as it is.
	WorkflowSeverityError WorkflowSeverity = "error"
	// WorkflowSeverityWarning means that it needs something that isn't in the commit, or
	// that it runs, but probably not as intended.
	WorkflowSeverityWarning WorkflowSeverity = "warning"
	// WorkflowSeverityInfo is for files that have no effect.
	WorkflowSeverityInfo WorkflowSeverity = "info"
)

// WorkflowDiagnosticCode identifies the kind of a diagnostic. The codes are stable.
type WorkflowDiagnosticCode string

// The codes of diagnostics.
const (
	WorkflowMalformed             WorkflowDiagnosticCode = "malformed"
	WorkflowMalformedExpression   WorkflowDiagnosticCode = "malformed_expression"
	WorkflowDuplicateKey          WorkflowDiagnosticCode = "duplicate_key"
	WorkflowUnknownKey            WorkflowDiagnosticCode = "unknown_key"
	WorkflowUnsupportedKey        WorkflowDiagnosticCode = "unsupported_key"
	WorkflowUnsupportedTrigger    WorkflowDiagnosticCode = "unsupported_trigger"
	WorkflowUnsupportedRunner     WorkflowDiagnosticCode = "unsupported_runner"
	WorkflowUnsupportedIdentity   WorkflowDiagnosticCode = "unsupported_identity_token"
	WorkflowUnsupportedContext    WorkflowDiagnosticCode = "unsupported_context"
	WorkflowUnsupportedFunction   WorkflowDiagnosticCode = "unsupported_function"
	WorkflowUnsupportedFileMode   WorkflowDiagnosticCode = "unsupported_file_mode"
	WorkflowUnresolvedExpression  WorkflowDiagnosticCode = "unresolved_expression"
	WorkflowUnresolvedReference   WorkflowDiagnosticCode = "unresolved_external_reference"
	WorkflowMissingReference      WorkflowDiagnosticCode = "missing_local_reference"
	WorkflowMissingInput          WorkflowDiagnosticCode = "missing_input"
	WorkflowUnknownInput          WorkflowDiagnosticCode = "unknown_input"
	WorkflowWrongInputType        WorkflowDiagnosticCode = "wrong_input_type"
	WorkflowUnknownNeed           WorkflowDiagnosticCode = "unknown_need"
	WorkflowNeedsCycle            WorkflowDiagnosticCode = "needs_cycle"
	WorkflowCallCycle             WorkflowDiagnosticCode = "call_cycle"
	WorkflowExcessiveExpansion    WorkflowDiagnosticCode = "excessive_expansion"
	WorkflowLimitExceeded         WorkflowDiagnosticCode = "limit_exceeded"
	WorkflowIgnoredFile           WorkflowDiagnosticCode = "ignored_file"
	WorkflowChangedPathsUnknown   WorkflowDiagnosticCode = "changed_paths_unknown"
	WorkflowDiagnosticsIncomplete WorkflowDiagnosticCode = "diagnostics_incomplete"
)

// WorkflowLocation is a place in a file. Line and Column start at 1. They are both 0 if
// the place is the whole file.
type WorkflowLocation struct {
	Path         string
	Line, Column int
}

// WorkflowDiagnostic is a problem in a workflow file.
type WorkflowDiagnostic struct {
	WorkflowLocation
	Severity WorkflowSeverity
	Code     WorkflowDiagnosticCode
	Message  string
}

// String has the form that editors and terminals understand.
func (d WorkflowDiagnostic) String() string {
	return fmt.Sprintf("%s:%d:%d: %s: %s (%s)", d.Path, d.Line, d.Column, d.Severity, d.Message, d.Code)
}

// WorkflowPlan is one pipeline that can run.
type WorkflowPlan struct {
	WorkflowFile
	// Name is what the file calls itself, or its path.
	Name string
	// RunName is the title for its runs, or empty.
	RunName     WorkflowValue
	Triggers    []WorkflowTrigger
	Environment []WorkflowVariable
	Defaults    WorkflowDefaults
	// Permissions is nil if the file doesn't say.
	Permissions *WorkflowPermissions
	Concurrency *WorkflowConcurrency
	// Jobs are in the order of the file.
	Jobs []WorkflowJob
}

// Job returns the job with an ID, or nil.
func (p *WorkflowPlan) Job(id string) *WorkflowJob {
	for i := range p.Jobs {
		if p.Jobs[i].ID == id {
			return &p.Jobs[i]
		}
	}
	return nil
}

// WorkflowValueType is the type that a value has in the file.
type WorkflowValueType string

// The types of values.
const (
	WorkflowValueText    WorkflowValueType = "text"
	WorkflowValueNumber  WorkflowValueType = "number"
	WorkflowValueBoolean WorkflowValueType = "boolean"
	WorkflowValueNull    WorkflowValueType = "null"
)

// WorkflowValue is a text of the file. Nothing in it was evaluated.
type WorkflowValue struct {
	Text string
	// Type is empty if the format doesn't say, or if the value is Dynamic.
	Type WorkflowValueType
	// Dynamic says that Text has expressions, which only a run can evaluate.
	Dynamic  bool
	Location WorkflowLocation
}

// WorkflowVariable is a named value: a variable, an argument or an output.
type WorkflowVariable struct {
	Name string
	WorkflowValue
}

// WorkflowDefaults apply to the commands of a pipeline or job.
type WorkflowDefaults struct {
	Shell, WorkingDirectory WorkflowValue
}

// WorkflowPermissions are the rights that a pipeline or job asks for.
type WorkflowPermissions struct {
	// All is the access to every scope, such as "read-all", or empty.
	All      string
	Scopes   []WorkflowVariable
	Location WorkflowLocation
}

// WorkflowConcurrency lets only one run of a group go on at a time.
type WorkflowConcurrency struct {
	Group WorkflowValue
	// CancelRunning says whether a new run cancels the one that is running.
	CancelRunning WorkflowValue
}

// WorkflowEventKind is what can start a pipeline.
type WorkflowEventKind string

// The kinds of events.
const (
	WorkflowEventPush        WorkflowEventKind = "push"
	WorkflowEventPullRequest WorkflowEventKind = "pull_request"
	WorkflowEventTag         WorkflowEventKind = "tag"
	WorkflowEventSchedule    WorkflowEventKind = "schedule"
	WorkflowEventManual      WorkflowEventKind = "manual"
	// WorkflowEventCall is another pipeline that calls this one. Only triggers have it.
	WorkflowEventCall WorkflowEventKind = "call"
	// WorkflowEventOther is an event that Combine doesn't have. Only triggers have it.
	WorkflowEventOther WorkflowEventKind = "other"
)

// WorkflowTrigger is one way to start a pipeline.
type WorkflowTrigger struct {
	Event WorkflowEventKind
	// Name is the event's name in the file.
	Name string
	// Branches, Tags and Paths limit the trigger. Their patterns have the syntax of
	// the format.
	Branches, Tags, Paths WorkflowFilter
	// Activities are what must have happened to a pull request. Empty means the
	// format's default.
	Activities []string
	// Schedule is a cron expression with five fields, in UTC.
	Schedule string
	Inputs   []WorkflowInput
	// Secrets are the names that a caller passes, and Outputs what it gets back.
	Secrets  []WorkflowInput
	Outputs  []WorkflowVariable
	Location WorkflowLocation
}

// WorkflowFilter has the patterns for one property of an event. At most one of the
// two lists is set. Neither is set if the trigger isn't limited by it.
type WorkflowFilter struct {
	Include, Exclude []string
}

// Empty reports whether there is no filter.
func (f WorkflowFilter) Empty() bool { return len(f.Include) == 0 && len(f.Exclude) == 0 }

// WorkflowInput declares an input or a secret of a pipeline or action.
type WorkflowInput struct {
	Name, Type string
	Required   bool
	Default    WorkflowValue
	// Options are the allowed values, or empty.
	Options  []string
	Location WorkflowLocation
}

// WorkflowJob is a part of a pipeline that runs on one machine, or a call of another
// pipeline.
type WorkflowJob struct {
	ID          string
	Name        WorkflowValue
	Runner      WorkflowRunner
	Needs       []WorkflowNeed
	Condition   WorkflowValue
	Environment []WorkflowVariable
	Defaults    WorkflowDefaults
	Permissions *WorkflowPermissions
	Concurrency *WorkflowConcurrency
	Matrix      *WorkflowMatrix
	Container   *WorkflowContainer
	Services    []WorkflowService
	Steps       []WorkflowStep
	Artifacts   []WorkflowArtifact
	Outputs     []WorkflowVariable
	// Calls is the pipeline that the job runs instead of steps, or nil. Arguments and
	// Secrets go to it.
	Calls     *WorkflowReference
	Arguments []WorkflowVariable
	Secrets   []WorkflowVariable
	// InheritSecrets passes all secrets on.
	InheritSecrets  bool
	TimeoutMinutes  WorkflowValue
	ContinueOnError WorkflowValue
	Location        WorkflowLocation
}

// WorkflowNeed is a job that must have finished first.
type WorkflowNeed struct {
	Job      string
	Location WorkflowLocation
}

// WorkflowRunner says on which machine a job wants to run.
type WorkflowRunner struct {
	Group    WorkflowValue
	Labels   []WorkflowValue
	Location WorkflowLocation
}

// WorkflowMatrix declares the variants of a job.
type WorkflowMatrix struct {
	// Dynamic is the expression that makes the whole matrix during a run, if any.
	Dynamic          WorkflowValue
	Axes             []WorkflowField
	Include, Exclude []WorkflowData
	// Expanded says that Jobs has all jobs that the matrix makes. Otherwise Jobs is
	// empty, and a diagnostic says why: only a run knows them, there are too many, or
	// the matrix is wrong.
	Expanded    bool
	Jobs        []WorkflowMatrixJob
	FailFast    WorkflowValue
	MaxParallel WorkflowValue
	Location    WorkflowLocation
}

// WorkflowMatrixJob is one of the jobs that a matrix makes. Its place in
// WorkflowMatrix.Jobs is its index in a run.
type WorkflowMatrixJob struct {
	// Values are as in the file. Some may be Dynamic.
	Values []WorkflowField
}

// WorkflowDataKind says which part of a WorkflowData is set.
type WorkflowDataKind string

// The kinds of data.
const (
	WorkflowDataScalar WorkflowDataKind = "scalar"
	WorkflowDataList   WorkflowDataKind = "list"
	WorkflowDataObject WorkflowDataKind = "object"
)

// WorkflowData is a value that can have a structure.
type WorkflowData struct {
	Kind   WorkflowDataKind
	Scalar WorkflowValue
	Items  []WorkflowData
	Fields []WorkflowField
}

// WorkflowField is a named part of a WorkflowData.
type WorkflowField struct {
	Name string
	WorkflowData
}

// WorkflowContainer is a container that a job runs in or beside.
type WorkflowContainer struct {
	Image       WorkflowValue
	Environment []WorkflowVariable
	Ports       []WorkflowValue
	Volumes     []WorkflowValue
	Options     WorkflowValue
	Location    WorkflowLocation
}

// WorkflowService is a container that runs beside a job, under its name.
type WorkflowService struct {
	Name string
	WorkflowContainer
}

// WorkflowStep is one command, or one use of a reusable step.
type WorkflowStep struct {
	ID        string
	Name      WorkflowValue
	Condition WorkflowValue
	// Run is the script. Uses is set instead for a reusable step.
	Run              WorkflowValue
	Uses             *WorkflowReference
	Shell            WorkflowValue
	WorkingDirectory WorkflowValue
	Arguments        []WorkflowVariable
	Environment      []WorkflowVariable
	TimeoutMinutes   WorkflowValue
	ContinueOnError  WorkflowValue
	Location         WorkflowLocation
}

// WorkflowReferenceKind says where a reference leads.
type WorkflowReferenceKind string

// The kinds of references.
const (
	WorkflowReferenceLocal     WorkflowReferenceKind = "local"
	WorkflowReferenceExternal  WorkflowReferenceKind = "external"
	WorkflowReferenceContainer WorkflowReferenceKind = "container"
)

// WorkflowReference names a pipeline or reusable step that is defined elsewhere.
type WorkflowReference struct {
	Kind WorkflowReferenceKind
	// Text is the reference as written.
	Text string
	// Path is the file in the commit that a local reference leads to. It is empty if
	// there is none.
	Path     string
	Location WorkflowLocation
}

// WorkflowArtifact is a set of files that a job stores for, or takes from, others.
type WorkflowArtifact struct {
	// Name is empty for the format's default, or for all when Fetch is set.
	Name WorkflowValue
	// Paths has the files as written, which may be patterns on several lines.
	Paths WorkflowValue
	// Fetch says that the job takes the files.
	Fetch    bool
	Location WorkflowLocation
}

// WorkflowActionKind says how a reusable step runs.
type WorkflowActionKind string

// The kinds of reusable steps.
const (
	WorkflowActionSteps     WorkflowActionKind = "steps"
	WorkflowActionContainer WorkflowActionKind = "container"
	WorkflowActionScript    WorkflowActionKind = "script"
)

// WorkflowLocalAction is a reusable step that is defined in the commit. Its file is
// also in the inventory.
type WorkflowLocalAction struct {
	// Path is the file that defines it.
	Path, Name string
	Kind       WorkflowActionKind
	Inputs     []WorkflowInput
	Outputs    []WorkflowVariable
	// Steps are set for WorkflowActionSteps.
	Steps []WorkflowStep
	// Runtime is the image of a container, or the interpreter of a script.
	Runtime WorkflowValue
	// Entrypoints are the scripts, or programs in the container, that it runs.
	Entrypoints []WorkflowVariable
	Arguments   []WorkflowValue
	Environment []WorkflowVariable
	Location    WorkflowLocation
}

// WorkflowEvent is something that happened and may start pipelines.
type WorkflowEvent struct {
	Kind WorkflowEventKind
	// Branch is the branch that was pushed, or the target of the pull request. Tag is
	// the tag that was pushed. Both are short names.
	Branch, Tag string
	// Activity is what happened to the pull request, such as "opened".
	Activity string
	// ChangedPaths are the changed files. Nil means that they aren't known.
	ChangedPaths []string
	// Schedule is the cron expression that is due. Empty stands for any.
	Schedule string
	// CommitMessage is the whole message of the head commit: the last one of the push, or
	// of the pull request. A format may let it ask for no runs.
	CommitMessage string
	// PushCommitMessages are the whole messages of all commits of a push, if they are
	// known. A format may let any of them ask for no runs of the push. They say nothing
	// about a pull request, where only the head commit counts.
	PushCommitMessages []string
}

// WorkflowMatch is the answer of WorkflowFormat.Match.
type WorkflowMatch struct {
	Matched bool
	// Trigger is the first trigger that matched, or nil.
	Trigger *WorkflowTrigger
	// SkipReason says why the event doesn't start the plan although a trigger fits. It
	// is empty if none does, or if Matched is true.
	SkipReason string
	// Diagnostics say what could not be decided.
	Diagnostics []WorkflowDiagnostic
}

// CleanWorkflowPath resolves a path in a file against a directory of the commit. It
// reports false if the result is outside of the commit. The root is "".
func CleanWorkflowPath(dir, name string) (string, bool) {
	if strings.HasPrefix(name, "/") || strings.Contains(name, "\x00") {
		return "", false
	}
	p := path.Join(dir, name)
	switch {
	case p == ".." || strings.HasPrefix(p, "../"):
		return "", false
	case p == ".":
		return "", true
	}
	return p, true
}

// FindWorkflowCycles returns one cycle for each group of nodes that all reach each
// other, in the order of nodes. A cycle starts at the node of its group that comes first
// in nodes, is as short as possible, and lists every node once. Edges to anything that
// isn't in nodes are ignored. The time grows only with the size of the graph, however
// many cycles it has.
func FindWorkflowCycles(nodes []string, edges func(string) []string) [][]string {
	index := make(map[string]int, len(nodes))
	for i, n := range nodes {
		index[n] = i
	}
	next := make([][]int, len(nodes))
	for i, n := range nodes {
		for _, to := range edges(n) {
			if j, ok := index[to]; ok {
				next[i] = append(next[i], j)
			}
		}
	}
	groups := workflowGroups(next)
	var cycles [][]string
	seen := make([]bool, len(nodes)) // by group
	for i := range nodes {
		if index[nodes[i]] != i || seen[groups[i]] {
			continue
		}
		seen[groups[i]] = true
		// The shortest way from the node back to itself, inside of its group.
		before := map[int]int{}
		queue := []int{i}
		for len(queue) > 0 {
			at := queue[0]
			queue = queue[1:]
			for _, to := range next[at] {
				if _, known := before[to]; known || groups[to] != groups[i] {
					continue
				}
				before[to] = at
				queue = append(queue, to)
			}
			if _, back := before[i]; back {
				break
			}
		}
		last, back := before[i]
		if !back {
			continue
		}
		cycle := []string{nodes[i]}
		for at := last; at != i; at = before[at] {
			cycle = append(cycle, nodes[at])
		}
		slices.Reverse(cycle[1:])
		cycles = append(cycles, cycle)
	}
	return cycles
}

// workflowGroups gives each node of a graph the number of its strongly connected
// component (Tarjan's algorithm). It has a stack of its own instead of recursion,
// because the files decide how deep it gets.
func workflowGroups(next [][]int) []int {
	n := len(next)
	groups, number, low, edge := make([]int, n), make([]int, n), make([]int, n), make([]int, n)
	open := make([]bool, n)
	var path, stack []int
	count, group := 0, 0
	enter := func(v int) {
		count++
		number[v], low[v], open[v] = count, count, true
		path, stack = append(path, v), append(stack, v)
	}
	for start := range next {
		if number[start] != 0 {
			continue
		}
		enter(start)
		for len(path) > 0 {
			v := path[len(path)-1]
			if edge[v] < len(next[v]) {
				to := next[v][edge[v]]
				edge[v]++
				if number[to] == 0 {
					enter(to)
				} else if open[to] {
					low[v] = min(low[v], number[to])
				}
				continue
			}
			path = path[:len(path)-1]
			if len(path) > 0 {
				up := path[len(path)-1]
				low[up] = min(low[up], low[v])
			}
			if low[v] != number[v] {
				continue
			}
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				open[w], groups[w] = false, group
				if w == v {
					break
				}
			}
			group++
		}
	}
	return groups
}
