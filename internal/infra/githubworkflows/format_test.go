package githubworkflows

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/workflowformat/formattest"
)

type files = []domain.WorkflowFile

const (
	ciPath     = ".github/workflows/ci.yml"
	actionPath = ".github/actions/setup/action.yml"
)

const validWorkflow = `name: CI
on:
  push:
    branches: [main]
  workflow_dispatch:
permissions:
  contents: read
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - uses: ./.github/actions/setup
        with:
          version: "1"
      - run: make
  test:
    needs: build
    runs-on: ${{ matrix.os }}
    strategy:
      matrix:
        os: [ubuntu-latest, ubuntu-24.04]
    services:
      db:
        image: postgres:17
        ports: ["5432:5432"]
    steps:
      - name: Test
        if: success() && matrix.os != 'x'
        run: |
          make test
          echo "${{ github.sha }}"
`

const validAction = `name: Setup
description: Prepares the build
inputs:
  version:
    required: true
runs:
  using: composite
  steps:
    - run: echo "$V"
      shell: bash
      env:
        V: ${{ inputs.version }}
`

func validFiles() files {
	return files{
		formattest.File(".github/CODEOWNERS", "* @someone\n"),
		formattest.File(actionPath, validAction),
		formattest.File(ciPath, validWorkflow),
	}
}

// job returns a workflow whose one job has more lines, from line 6 on.
func job(lines ...string) string {
	return "on: push\njobs:\n  a:\n    steps:\n      - run: x\n    " + strings.Join(lines, "\n    ") + "\n"
}

// bomb expands to 10^9 values.
func bomb() string {
	var b strings.Builder
	b.WriteString("on: push\nx0: &x0 [lol]\n")
	for i := 1; i <= 7; i++ {
		fmt.Fprintf(&b, "x%d: &x%d [%s]\n", i, i, strings.TrimSuffix(strings.Repeat(fmt.Sprintf("*x%d, ", i-1), 20), ", "))
	}
	return b.String()
}

func TestConformance(t *testing.T) {
	one := func(content string, line, column int) formattest.Broken {
		return formattest.Broken{Files: files{formattest.File(ciPath, content)}, At: formattest.At{Path: ciPath, Line: line, Column: column}}
	}
	call := func(name string) string {
		return "on: workflow_call\njobs:\n  a:\n    uses: ./.github/workflows/" + name + "\n"
	}
	formattest.Run(t, formattest.Harness{
		Format:     New(),
		Valid:      validFiles(),
		NeedsCycle: one("on: push\njobs:\n  a:\n    needs: [b]\n    runs-on: linux\n    steps: [run: x]\n  b:\n    needs: a\n    runs-on: linux\n    steps: [run: x]\n", 4, 13),
		CallCycle: formattest.Broken{
			Files: files{formattest.File(".github/workflows/a.yml", call("b.yaml")), formattest.File(".github/workflows/b.yaml", call("a.yml"))},
			At:    formattest.At{Path: ".github/workflows/a.yml", Line: 4, Column: 11},
		},
		Expansion:         one(bomb(), 6, 10),
		ExternalReference: one("on: push\njobs:\n  a:\n    runs-on: linux\n    steps:\n      - uses: actions/checkout@v6\n", 6, 15),
		MissingReference:  one("on: push\njobs:\n  a:\n    runs-on: linux\n    steps:\n      - uses: ./tools/gone\n", 6, 15),
		UnsupportedRunner: one(job("runs-on: macos-latest"), 6, 14),
		UnknownKey:        one(job("runs-on: linux", "colour: red"), 7, 5),
		Malformed:         one("on: push\njobs: [a]\n", 1, 1),
		UnknownNeed:       one(job("runs-on: linux", "needs: gone"), 7, 12),
		UnsupportedMode: formattest.Broken{
			Files: files{{Path: ciPath, Mode: domain.GitModeSymlink, Raw: []byte("../ci.yml")}},
			At:    formattest.At{Path: ciPath},
		},
	})
}

func read(t *testing.T, f ...domain.WorkflowFile) *domain.WorkflowSet {
	t.Helper()
	set, err := New().Read(t.Context(), formattest.NewTree(f...), domain.WorkflowLimits{})
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func workflow(t *testing.T, content string) *domain.WorkflowSet {
	t.Helper()
	return read(t, formattest.File(ciPath, content))
}

// problems returns the errors and warnings as "line:column code".
func problems(set *domain.WorkflowSet) []string {
	var out []string
	for _, d := range set.Diagnostics {
		out = append(out, fmt.Sprintf("%d:%d %s", d.Line, d.Column, d.Code))
	}
	return out
}

func TestPlan(t *testing.T) {
	set := workflow(t, `name: Release
run-name: Release ${{ github.ref_name }}
on: workflow_dispatch
env: {A: 1}
defaults: {run: {shell: bash}}
concurrency: {group: release, cancel-in-progress: true}
jobs:
  build:
    name: Build
    runs-on: [self-hosted, linux]
    container: golang:1.26
    timeout-minutes: 5
    continue-on-error: false
    outputs: {v: "${{ steps.v.outputs.v }}"}
    strategy:
      fail-fast: false
      matrix:
        go: ["1.25", "1.26"]
        include: [{go: "1.27", tip: true}]
    steps:
      - {id: v, run: ./version, working-directory: web, shell: sh}
      - uses: actions/upload-artifact@v4
        with: {name: out, path: "dist/*"}
      - uses: actions/download-artifact@v4
`)
	if got := problems(set); !slices.Equal(got, []string{"22:15 unresolved_external_reference", "24:15 unresolved_external_reference"}) {
		t.Fatal(set.Diagnostics)
	}
	p := set.Plans[0]
	j := p.Job("build")
	for name, ok := range map[string]bool{
		"name":        p.Name == "Release" && p.RunName.Dynamic,
		"env":         len(p.Environment) == 1 && p.Environment[0].Name == "A" && p.Environment[0].Text == "1",
		"defaults":    p.Defaults.Shell.Text == "bash",
		"concurrency": p.Concurrency.Group.Text == "release" && p.Concurrency.CancelRunning.Text == "true",
		"job":         j.Name.Text == "Build" && j.TimeoutMinutes.Text == "5" && j.ContinueOnError.Text == "false",
		"runner":      len(j.Runner.Labels) == 2 && j.Runner.Labels[1].Text == "linux",
		"container":   j.Container.Image.Text == "golang:1.26",
		"outputs":     len(j.Outputs) == 1 && j.Outputs[0].Dynamic,
		"matrix":      len(j.Matrix.Axes) == 1 && len(j.Matrix.Axes[0].Items) == 2 && len(j.Matrix.Include) == 1 && j.Matrix.FailFast.Text == "false",
		"step":        j.Steps[0].ID == "v" && j.Steps[0].Run.Text == "./version" && j.Steps[0].WorkingDirectory.Text == "web" && j.Steps[0].Shell.Text == "sh",
		"artifacts":   len(j.Artifacts) == 2 && j.Artifacts[0].Name.Text == "out" && j.Artifacts[0].Paths.Text == "dist/*" && !j.Artifacts[0].Fetch && j.Artifacts[1].Fetch,
	} {
		if !ok {
			t.Errorf("%s is wrong: %+v", name, p)
		}
	}
}

func TestDiagnostics(t *testing.T) {
	for name, tc := range map[string]struct {
		content string
		want    []string
	}{
		"macOS in a matrix":        {job("strategy: {matrix: {os: [ubuntu-latest, macos-14]}}", "runs-on: ${{ matrix.os }}"), []string{"7:14 unsupported_runner"}},
		"Windows in an include":    {job("strategy: {matrix: {include: [{on: {os: Windows-2025}}]}}", "runs-on: ${{ matrix.on['os'] }}"), []string{"7:14 unsupported_runner"}},
		"part of a runner":         {job("strategy: {matrix: {os: [macos, ubuntu]}}", "runs-on: ${{ matrix.os }}-latest"), []string{"7:14 unsupported_runner"}},
		"runner of an expression":  {job("runs-on: ${{ inputs.os || 'macos-14' }}"), []string{"6:14 unresolved_expression"}},
		"runner of a dynamic axis": {job("strategy: {matrix: {os: '${{ fromJSON(inputs.x) }}'}}", "runs-on: ${{ matrix.os }}"), []string{"6:29 unresolved_expression", "7:14 unresolved_expression"}},
		"own runner":               {job("runs-on: {group: big, labels: gpu}"), []string{"6:22 unsupported_runner", "6:35 unsupported_runner"}},
		"OIDC of a job":            {job("runs-on: linux", "permissions: {id-token: write}"), []string{"7:19 unsupported_identity_token"}},
		"OIDC in write-all":        {"permissions: write-all\n" + job("runs-on: linux"), []string{"1:14 unsupported_identity_token"}},
		"id-token none":            {job("runs-on: linux", "permissions: {id-token: none}"), nil},
		"unknown permission":       {job("runs-on: linux", "permissions: {coffee: read, contents: admin}"), []string{"7:19 unknown_key", "7:43 malformed"}},
		"environment":              {job("runs-on: linux", "environment: prod"), []string{"7:5 unsupported_key"}},
		"unknown key":              {"colour: red\n" + job("runs-on: linux"), []string{"1:1 unknown_key"}},
		"merge key":                {job("runs-on: linux", "<<: {name: x}"), []string{"7:5 unknown_key"}},
		"duplicate key":            {job("runs-on: linux", "runs-on: linux"), []string{"7:5 duplicate_key"}},
		"unknown context":          {job("runs-on: linux", "name: x ${{ gitlab.ref }}"), []string{"7:13 unsupported_context"}},
		"context in a wrong place": {job("runs-on: linux", "if: steps.x.outcome == 'y'"), []string{"7:9 unsupported_context"}},
		"secret":                   {job("runs-on: linux", "env: {T: '${{ secrets.T }}'}"), []string{"7:15 unsupported_context"}},
		"unknown function":         {job("runs-on: linux", "if: explode()"), []string{"7:9 unsupported_function"}},
		"wrong expression":         {job("runs-on: linux", "if: a =="), []string{"7:9 malformed_expression"}},
		"open expression":          {job("runs-on: linux", "name: ${{ github.sha }"), []string{"7:11 malformed_expression"}},
		"expression in a trigger":  {"on: {push: {branches: ['${{ github.ref }}']}}\njobs: {a: {runs-on: linux, steps: [run: x]}}", []string{"1:25 malformed_expression"}},
		"place in a script": {
			"on: push\njobs:\n  a:\n    runs-on: linux\n    steps:\n      - run: |\n          one\n          two é ${{ nothing.x }}\n",
			[]string{"8:17 unsupported_context"},
		},
		"other event":       {"on: [push, release, explosion]\njobs: {a: {runs-on: linux, steps: [run: x]}}", []string{"1:12 unsupported_trigger", "1:21 unsupported_trigger"}},
		"both filters":      {"on: {push: {branches: [a], branches-ignore: [b]}}\njobs: {a: {runs-on: linux, steps: [run: x]}}", []string{"1:6 malformed"}},
		"wrong pattern":     {"on: {push: {branches: ['+a']}}\njobs: {a: {runs-on: linux, steps: [run: x]}}", []string{"1:24 malformed"}},
		"wrong cron":        {"on: {schedule: [{cron: '@daily'}]}\njobs: {a: {runs-on: linux, steps: [run: x]}}", []string{"1:24 malformed"}},
		"no jobs":           {"on: push\n", []string{"1:1 malformed"}},
		"empty":             {"", []string{"1:1 malformed"}},
		"two documents":     {"on: push\n---\non: push\n", []string{"2:1 malformed"}},
		"not YAML":          {"on: push\njobs:\n\ta: b\n", []string{"3:1 malformed"}},
		"no runner":         {job("name: x"), []string{"3:3 malformed"}},
		"run and uses":      {"on: push\njobs:\n  a:\n    runs-on: linux\n    steps:\n      - {run: x, uses: docker://alpine}\n", []string{"6:9 malformed", "6:24 unresolved_external_reference"}},
		"action no version": {"on: push\njobs:\n  a:\n    runs-on: linux\n    steps:\n      - uses: actions/checkout\n", []string{"6:15 malformed"}},
		"outside":           {"on: push\njobs:\n  a:\n    runs-on: linux\n    steps:\n      - uses: ./../../etc\n", []string{"6:15 missing_local_reference"}},
		"missing workflow":  {"on: push\njobs:\n  a:\n    uses: ./.github/workflows/gone.yml\n", []string{"4:11 missing_local_reference"}},
		"external workflow": {"on: push\njobs:\n  a:\n    uses: o/r/.github/workflows/x.yml@v1\n", []string{"4:11 unresolved_external_reference"}},
		"self need":         {job("runs-on: linux", "needs: a"), []string{"7:12 needs_cycle"}},
		"self call":         {"on: workflow_call\njobs:\n  a:\n    uses: ./.github/workflows/ci.yml\n", []string{"4:11 call_cycle"}},
		"not callable":      {"on: push\njobs:\n  a:\n    uses: ./.github/workflows/ci.yml\n", []string{"4:11 call_cycle", "4:11 malformed"}},
	} {
		t.Run(name, func(t *testing.T) {
			set := workflow(t, tc.content)
			if got := problems(set); !slices.Equal(got, tc.want) {
				t.Errorf("got %v\nwant %q", set.Diagnostics, tc.want)
			}
		})
	}
}

func TestExpansionLimits(t *testing.T) {
	long := "x: &x " + strings.Repeat("a", 200_000) + "\ny: [" + strings.Repeat("*x, ", 1000) + "*x]\n"
	loop := "x: &x [*x]\n"
	deep := "x: " + strings.Repeat("[", 200) + strings.Repeat("]", 200) + "\n"
	for name, content := range map[string]string{"values": bomb(), "text": long, "loop": loop, "depth": deep} {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			set := workflow(t, content)
			formattest.Diagnostic(t, set.Diagnostics, domain.WorkflowExcessiveExpansion)
			if len(set.Plans) > 0 {
				t.Error("there is a plan")
			}
			if d := time.Since(start); d > 10*time.Second {
				t.Errorf("it took %v", d)
			}
		})
	}
	set := workflow(t, "on: {push: {paths: &p [a, b]}, pull_request: {paths: *p}}\njobs: {a: {runs-on: linux, steps: [run: x]}}")
	if len(set.Diagnostics) > 0 || !slices.Equal(set.Plans[0].Triggers[2].Paths.Include, []string{"a", "b"}) {
		t.Errorf("a normal alias: %+v", set)
	}
}

func TestOversizedFile(t *testing.T) {
	set := read(t, append(validFiles(), formattest.File(".github/workflows/big.yml", "# "+strings.Repeat("x", 600<<10)))...)
	d := formattest.Diagnostic(t, set.Diagnostics, domain.WorkflowLimitExceeded)
	if d.Path != ".github/workflows/big.yml" || len(set.Diagnostics) != 1 || len(set.Plans) != 1 {
		t.Errorf("%v, %d plans", set.Diagnostics, len(set.Plans))
	}
}

func TestInventory(t *testing.T) {
	owners := domain.WorkflowFile{Path: "CODEOWNERS", Mode: domain.GitModeExecutable, Raw: []byte("\xff\x00* @a\r\n")}
	set := read(t, append(validFiles(), owners,
		formattest.File("docs/CODEOWNERS", "* @b"),
		formattest.File(".github/ISSUE_TEMPLATE/bug.yml", "name: Bug"),
		formattest.File(".github/ISSUE_TEMPLATE/config.yml", "x: y"),
		formattest.File(".github/ISSUE_TEMPLATE.md", "old"),
		formattest.File(".github/pull_request_template.md", "pr"),
		formattest.File(".github/PULL_REQUEST_TEMPLATE/big.md", "big"),
		formattest.File("PULL_REQUEST_TEMPLATE.md", "root"),
		formattest.File(".github/dependabot.yml", "version: 2"),
		formattest.File("dependabot.yml", "not here"),
		formattest.File(".github/workflows/README.md", "text"),
		formattest.File("src/CODEOWNERS", "not here"),
	)...)
	got := map[string]domain.RepoAutomationKind{}
	for _, f := range set.Inventory.Files {
		got[f.Path] = f.Kind
		if f.Path == owners.Path && !reflect.DeepEqual(f.WorkflowFile, owners) {
			t.Errorf("CODEOWNERS changed: %+v", f)
		}
	}
	if want := map[string]domain.RepoAutomationKind{
		"CODEOWNERS": domain.RepoAutomationCodeOwners, ".github/CODEOWNERS": domain.RepoAutomationCodeOwners, "docs/CODEOWNERS": domain.RepoAutomationCodeOwners,
		".github/ISSUE_TEMPLATE/bug.yml": domain.RepoAutomationIssueTemplate, ".github/ISSUE_TEMPLATE/config.yml": domain.RepoAutomationIssueTemplate,
		".github/ISSUE_TEMPLATE.md":        domain.RepoAutomationIssueTemplate,
		".github/pull_request_template.md": domain.RepoAutomationPullRequestTemplate, ".github/PULL_REQUEST_TEMPLATE/big.md": domain.RepoAutomationPullRequestTemplate,
		"PULL_REQUEST_TEMPLATE.md": domain.RepoAutomationPullRequestTemplate, ".github/dependabot.yml": domain.RepoAutomationDependencyUpdates,
		actionPath: domain.RepoAutomationLocalAction,
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("inventory %v", got)
	}
	if len(set.Plans) != 1 || set.Plans[0].Path != ciPath {
		t.Errorf("%d plans", len(set.Plans))
	}
	if d := formattest.Diagnostic(t, set.Diagnostics, domain.WorkflowIgnoredFile); d.Path != ".github/workflows/README.md" || d.Severity != domain.WorkflowSeverityInfo {
		t.Error(d)
	}
}

func TestActions(t *testing.T) {
	uses := func(ref string) domain.WorkflowFile {
		return formattest.File(ciPath, "on: push\njobs: {a: {runs-on: linux, steps: [uses: "+ref+"]}}\n")
	}
	t.Run("script", func(t *testing.T) {
		set := read(t, uses("./"), formattest.File("action.yaml", "name: N\nruns: {using: node24, main: dist/main.js, post: gone.js}\n"), formattest.File("dist/main.js", ""))
		if got := problems(set); !slices.Equal(got, []string{"2:49 missing_local_reference"}) || set.Diagnostics[0].Severity != domain.WorkflowSeverityWarning {
			t.Error(set.Diagnostics)
		}
		if a := set.Actions[0]; a.Kind != domain.WorkflowActionScript || a.Runtime.Text != "node24" || len(a.Entrypoints) != 2 {
			t.Errorf("%+v", a)
		}
	})
	t.Run("container", func(t *testing.T) {
		set := read(t, uses("./x"), formattest.File("x/action.yml", "runs: {using: docker, image: Dockerfile, args: [\"${{ inputs.a }}\"]}\n"), formattest.File("x/Dockerfile", "FROM scratch"))
		if len(set.Diagnostics) > 0 || set.Actions[0].Kind != domain.WorkflowActionContainer || len(set.Actions[0].Arguments) != 1 {
			t.Errorf("%+v", set)
		}
	})
	t.Run("only a Dockerfile", func(t *testing.T) {
		set := read(t, uses("./x"), formattest.File("x/Dockerfile", "FROM scratch"))
		if len(set.Diagnostics) > 0 || len(set.Actions) != 1 || set.Plans[0].Jobs[0].Steps[0].Uses.Path != "x/Dockerfile" {
			t.Errorf("%+v", set)
		}
	})
	t.Run("cycle through the root", func(t *testing.T) {
		action := func(ref string) string { return "runs:\n  using: composite\n  steps:\n    - uses: " + ref + "\n" }
		set := read(t, uses("./x"), formattest.File("x/action.yml", action("./y")), formattest.File("y/action.yml", action("./x")))
		d := formattest.Diagnostic(t, set.Diagnostics, domain.WorkflowCallCycle)
		if d.Path != "x/action.yml" || d.Line != 4 || d.Column != 13 || len(set.Diagnostics) != 1 {
			t.Error(set.Diagnostics)
		}
	})
	t.Run("not used", func(t *testing.T) {
		set := read(t, formattest.File(".github/actions/a/b/action.yml", "runs: {using: python}\n"))
		if got := problems(set); !slices.Equal(got, []string{"1:7 malformed"}) || len(set.Inventory.Files) != 1 {
			t.Error(set.Diagnostics)
		}
	})
}

func TestMatch(t *testing.T) {
	push := func(branch string, paths ...string) domain.WorkflowEvent {
		return domain.WorkflowEvent{Kind: domain.WorkflowEventPush, Branch: branch, ChangedPaths: paths}
	}
	tag := func(name string) domain.WorkflowEvent {
		return domain.WorkflowEvent{Kind: domain.WorkflowEventTag, Tag: name}
	}
	pr := func(activity, branch string, paths ...string) domain.WorkflowEvent {
		return domain.WorkflowEvent{Kind: domain.WorkflowEventPullRequest, Activity: activity, Branch: branch, ChangedPaths: paths}
	}
	for _, tc := range []struct {
		on    string
		event domain.WorkflowEvent
		want  bool
	}{
		{"push", push("x"), true},
		{"push", tag("v1"), true},
		{"{push: {branches: [main]}}", tag("v1"), false},
		{"{push: {tags: ['v*']}}", tag("v1"), true},
		{"{push: {tags: ['v*']}}", push("v1"), false},
		{"{push: {tags-ignore: ['v*']}}", tag("v1"), false},
		{"{push: {tags: [v1], branches: [main]}}", push("main"), true},
		{"{push: {paths: [src/**]}}", tag("v1"), true},
		{"{push: {paths: [src/**]}}", push("x", "README.md", "src/a/b.go"), true},
		{"{push: {paths: [src/**]}}", push("x", "README.md"), false},
		{"{push: {paths: [src/**]}}", push("x"), true}, // unknown files
		{"{push: {paths-ignore: ['**.md']}}", push("x", "docs/a.md"), false},
		{"{push: {paths-ignore: ['**.md']}}", push("x", "docs/a.md", "a.go"), true},
		{"{push: {branches: ['release/**', '!release/**-alpha']}}", push("release/1-alpha"), false},
		{"{push: {branches: ['release/**', '!release/**-alpha']}}", push("release/1"), true},
		{"{push: {branches: ['!a', '*']}}", push("a"), true},
		{"{push: {branches-ignore: [main]}}", push("main"), false},
		{"pull_request", pr("opened", "main"), true},
		{"pull_request", pr("closed", "main"), false},
		{"{pull_request: {types: [closed]}}", pr("closed", "main"), true},
		{"{pull_request: {branches: [main]}}", pr("opened", "dev"), false},
		{"{schedule: [{cron: '0 1 * * *'}, {cron: '0  2 * * 1'}]}", domain.WorkflowEvent{Kind: domain.WorkflowEventSchedule, Schedule: "0 2 * * 1"}, true},
		{"{schedule: [{cron: '0 1 * * *'}]}", domain.WorkflowEvent{Kind: domain.WorkflowEventSchedule, Schedule: "0 3 * * *"}, false},
		{"{schedule: [{cron: '0 1 * * *'}]}", domain.WorkflowEvent{Kind: domain.WorkflowEventSchedule}, true},
		{"workflow_dispatch", domain.WorkflowEvent{Kind: domain.WorkflowEventManual}, true},
		{"push", domain.WorkflowEvent{Kind: domain.WorkflowEventManual}, false},
	} {
		set := workflow(t, "on: "+tc.on+"\njobs: {a: {runs-on: linux, steps: [run: x]}}")
		if len(set.Diagnostics) > 0 {
			t.Fatal(set.Diagnostics)
		}
		if m := New().Match(&set.Plans[0], tc.event); m.Matched != tc.want {
			t.Errorf("%s with %+v: %+v", tc.on, tc.event, m)
		}
	}
	set := workflow(t, "on: {push: {paths: [a]}}\njobs: {a: {runs-on: linux, steps: [run: x]}}")
	formattest.Diagnostic(t, New().Match(&set.Plans[0], push("x")).Diagnostics, domain.WorkflowChangedPathsUnknown)
}

// Most of these are from GitHub's documentation.
func TestMatchSkipsPushAndHead(t *testing.T) {
	set := workflow(t, "on: {push: {branches: [main], tags: [v1]}, pull_request: , schedule: [{cron: '0 1 * * *'}], workflow_dispatch: }\njobs: {a: {runs-on: linux, steps: [run: x]}}")
	if len(set.Diagnostics) > 0 {
		t.Fatal(set.Diagnostics)
	}
	const (
		push     = domain.WorkflowEventPush
		tag      = domain.WorkflowEventTag
		pr       = domain.WorkflowEventPullRequest
		schedule = domain.WorkflowEventSchedule
		manual   = domain.WorkflowEventManual
		trailer  = "skip-checks: true"
	)
	for name, tc := range map[string]struct {
		kind   domain.WorkflowEventKind
		head   string
		pushed []string
		reason string // empty if the event starts the plan
	}{
		"push, only the head is known":     {push, "fix: b", nil, ""},
		"push, no commit asks":             {push, "fix: b", []string{"fix: a", "fix: b"}, ""},
		"push, an earlier commit asks":     {push, "fix: b", []string{"fix: a [skip ci]", "fix: b"}, "[skip ci]"},
		"push, an earlier trailer":         {push, "fix: b", []string{"fix: a\n\n\nskip-checks: true", "fix: b"}, trailer},
		"push, the head isn't in the list": {push, "fix: b [no ci]", []string{"fix: a"}, "[no ci]"},
		"tag, an earlier commit asks":      {tag, "fix: b", []string{"fix: a [skip ci]", "fix: b"}, "[skip ci]"},
		"pull request, an earlier commit":  {pr, "fix: b", []string{"fix: a [skip ci]", "fix: b"}, ""},
		"pull request, an earlier trailer": {pr, "fix: b", []string{"fix: a\n\n\nskip-checks: true"}, ""},
		"pull request, the head":           {pr, "fix: b [skip ci]", []string{"fix: a", "fix: b [skip ci]"}, "[skip ci]"},
		"pull request, trailer":            {pr, "fix: b\n\n\nskip-checks: true", nil, trailer},
		"schedule":                         {schedule, "x\n\n\nskip-checks: true", []string{"[skip ci]"}, ""},
		"manual":                           {manual, "x\n\n\nskip-checks: true", []string{"[skip ci]"}, ""},

		"trailer without a space":         {push, "x\n\n\nskip-checks:true", nil, trailer},
		"trailer with CRLF":               {push, "x\r\n\r\n\r\nskip-checks: true\r\n", nil, trailer},
		"trailer with CRLF, no space":     {push, "x\r\n\r\n\r\nskip-checks:true", nil, trailer},
		"trailer in mixed case":           {push, "x\n\n\nSkip-Checks: TRUE", nil, trailer},
		"trailer, then white space":       {push, "x\n\nbody\n\n\nskip-checks: true \t\n\n", nil, trailer},
		"trailer after three empty lines": {push, "x\n\n\n\nskip-checks: true", nil, trailer},
		"trailer after one empty line":    {push, "x\n\nskip-checks: true", nil, ""},
		"the same with CRLF":              {push, "x\r\n\r\nskip-checks: true", nil, ""},
		"trailer after no empty line":     {push, "x\nskip-checks: true", nil, ""},
		"trailer in the body":             {push, "x\n\n\nskip-checks: true\n\nmore", nil, ""},
		"trailer in a line":               {push, "x\n\n\nuse skip-checks: true", nil, ""},
		"trailer that is false":           {push, "x\n\n\nskip-checks: false", nil, ""},
		"trailer with a longer value":     {push, "x\n\n\nskip-checks: trueish", nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			m := New().Match(&set.Plans[0], domain.WorkflowEvent{
				Kind: tc.kind, Branch: "main", Tag: "v1", CommitMessage: tc.head, PushCommitMessages: tc.pushed,
			})
			if m.Matched != (tc.reason == "") || (m.SkipReason != "") != (tc.reason != "") || !strings.Contains(m.SkipReason, tc.reason) {
				t.Errorf("%+v", m)
			}
		})
	}
}

func TestPatterns(t *testing.T) {
	for _, tc := range []struct {
		pattern, name string
		want          bool
	}{
		{"feature/*", "feature/my-branch", true},
		{"feature/*", "feature/a/b", false},
		{"feature/**", "feature/a/b", true},
		{"*", "a/b", false},
		{"**", "a/b", true},
		{"*feature", "ver-10-feature", true},
		{"v2*", "v2.9", true},
		{"v[12].[0-9]+.[0-9]+", "v1.10.1", true},
		{"v[12].[0-9]+.[0-9]+", "v3.1.1", false},
		{"*.jsx?", "page.js", true},
		{"*.jsx?", "page.jsx", true},
		{"*.jsx?", "page.jsxx", false},
		{"docs/**/*.md", "docs/README.md", true},
		{"docs/**/*.md", "docs/a/b.md", true},
		{"**/docs/**", "docs/hello.md", true},
		{"**/README.md", "README.md", true},
		{"**/README.md", "js/README.md", true},
		{"**/README.md", "MYREADME.md", false},
		{"**/*src/**", "my-src/code/js/app.js", true},
		{"**/migrate-*.sql", "db/sept/migrate-v1.sql", true},
		{`a\*`, "a*", true},
		{`a\*`, "ab", false},
		{"a.b", "axb", false},
	} {
		p, err := compile(tc.pattern)
		if err != nil {
			t.Fatal(tc.pattern, err)
		}
		if p.MatchString(tc.name) != tc.want {
			t.Errorf("%s with %s: %v", tc.pattern, tc.name, !tc.want)
		}
	}
	for _, s := range []string{"", "!", "?a", "[", "[]", `a\`, "[z-a]", strings.Repeat("a", 1001)} {
		if _, err := compile(s); err == nil {
			t.Errorf("%.20q is accepted", s)
		}
	}
}

func TestExpressions(t *testing.T) {
	for s, ok := range map[string]bool{
		"github.event.pull_request.labels.*.name":                    true,
		"contains(fromJSON('[\"a\"]'), github.ref) && !cancelled()":  true,
		"github['ref'] == 'it''s }}' || (1.5 >= -2 && 0xff != null)": true,
		"!startsWith(github.ref, 'x')":                               true,
		"format('{0}', matrix.a[0])":                                 true,
		"":                                                           false,
		"a b":                                                        false,
		"f(a,)":                                                      false,
		"(a":                                                         false,
		"a.":                                                         false,
		"a = b":                                                      false,
		"\"a\"":                                                      false,
		strings.Repeat("(", 10_000) + "a" + strings.Repeat(")", 10_000): false,
	} {
		if _, err := parseExpression(s); (err == nil) != ok {
			t.Errorf("%.60s: %v", s, err)
		}
	}
}

// gitTree is a commit in a real repository.
type gitTree struct{ dir, commit string }

func (g gitTree) git(ctx context.Context, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, "git", append([]string{"-C", g.dir}, args...)...).Output()
}

func (g gitTree) Commit() string { return g.commit }

func (g gitTree) ls(ctx context.Context, name string) ([]domain.WorkflowTreeEntry, error) {
	args := []string{"ls-tree", "-lz", g.commit}
	if name != "" {
		args = append(args, "--", name)
	}
	out, err := g.git(ctx, args...)
	if err != nil {
		return nil, err
	}
	var entries []domain.WorkflowTreeEntry
	for line := range strings.SplitSeq(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		info, name, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		f := strings.Fields(info)
		mode, err := strconv.ParseUint(f[0], 8, 32)
		if err != nil {
			return nil, err
		}
		size, _ := strconv.ParseInt(f[3], 10, 64)
		entries = append(entries, domain.WorkflowTreeEntry{Path: name, Mode: domain.GitFileMode(mode), Size: size})
	}
	if len(entries) == 0 {
		return nil, domain.ErrFileNotFound
	}
	return entries, nil
}

func (g gitTree) Entry(ctx context.Context, name string) (domain.WorkflowTreeEntry, error) {
	e, err := g.ls(ctx, name)
	if err != nil {
		return domain.WorkflowTreeEntry{}, err
	}
	return e[0], nil
}

func (g gitTree) List(ctx context.Context, dir string, limit int) ([]domain.WorkflowTreeEntry, error) {
	if dir != "" {
		dir = path.Clean(dir) + "/"
	}
	e, err := g.ls(ctx, dir)
	if len(e) > limit {
		return nil, domain.ErrWorkflowLimit
	}
	return e, err
}

func (g gitTree) ReadBlob(ctx context.Context, name string, limit int64) ([]byte, error) {
	out, err := g.git(ctx, "cat-file", "blob", g.commit+":"+name)
	if int64(len(out)) > limit {
		return nil, domain.ErrWorkflowLimit
	}
	return out, err
}

// The plans are the same whatever the remote of the repository is.
func TestAnyRemote(t *testing.T) {
	var sets []*domain.WorkflowSet
	for _, remote := range []string{"https://github.com/o/r.git", "https://gitlab.example.com/o/r.git", ""} {
		g := gitTree{dir: t.TempDir()}
		must := func(args ...string) string {
			t.Helper()
			out, err := g.git(t.Context(), append([]string{"-c", "user.name=T", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "-c", "core.autocrlf=false"}, args...)...)
			if err != nil {
				var exit *exec.ExitError
				if errors.As(err, &exit) {
					t.Fatalf("git %v: %s", args, exit.Stderr)
				}
				t.Fatal(err)
			}
			return strings.TrimSpace(string(out))
		}
		must("init", "-q")
		if remote != "" {
			must("remote", "add", "origin", remote)
		}
		for _, f := range append(validFiles(), formattest.File(".gitlab-ci.yml", "test: {script: x}\n")) {
			name := filepath.Join(g.dir, f.Path)
			if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(name, f.Raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		must("add", ".")
		must("update-index", "--chmod=+x", ciPath)
		must("commit", "-q", "-m", "x")
		g.commit = must("rev-parse", "HEAD")
		// Only the commit counts, not the files on the disk.
		if err := os.RemoveAll(filepath.Join(g.dir, ".github")); err != nil {
			t.Fatal(err)
		}
		set, err := New().Read(t.Context(), g, domain.WorkflowLimits{})
		if err != nil {
			t.Fatal(err)
		}
		if len(set.Diagnostics) > 0 || len(set.Plans) != 1 || set.Plans[0].Mode != domain.GitModeExecutable || !bytes.Equal(set.Plans[0].Raw, []byte(validWorkflow)) {
			t.Fatalf("%q: %+v", remote, set)
		}
		set.Commit = ""
		sets = append(sets, set)
	}
	if !reflect.DeepEqual(sets[0], sets[1]) || !reflect.DeepEqual(sets[0], sets[2]) {
		t.Error("the results differ")
	}
}
