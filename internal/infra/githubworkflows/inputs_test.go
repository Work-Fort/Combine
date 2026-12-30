package githubworkflows

import (
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/workflowformat/formattest"
)

func TestInputsOfWorkflows(t *testing.T) {
	const callee = `on:
  workflow_call:
    inputs:
      must: {type: string, required: true}
      has: {type: string, required: true, default: ""}
      n: {type: number}
      b: {type: boolean}
jobs: {a: {runs-on: linux, steps: [run: x]}}
`
	for name, tc := range map[string]struct {
		with string
		want []string
	}{
		"all":              {"{must: 1, HAS: true, n: -1.5, b: false}", nil},
		"missing":          {"{n: 1}", []string{"4:11 missing_input"}},
		"unknown":          {"{must: x, other: 1}", []string{"5:28 unknown_input"}},
		"text for number":  {`{must: x, n: "1"}`, []string{"5:24 wrong_input_type"}},
		"text for boolean": {"{must: x, b: 'true'}", []string{"5:24 wrong_input_type"}},
		"null for boolean": {"{must: x, b: null}", []string{"5:24 wrong_input_type"}},
		"expressions":      {"{must: '${{ github.sha }}', n: '${{ inputs.n }}', b: '${{ github.actor }}'}", nil},
		"not one value":    {"{must: x, n: [1]}", []string{"5:24 malformed"}},
	} {
		t.Run(name, func(t *testing.T) {
			set := read(t,
				formattest.File(ciPath, "on: push\njobs:\n  a:\n    uses: ./.github/workflows/x.yml\n    with: "+tc.with+"\n"),
				formattest.File(".github/workflows/x.yml", callee))
			if got := problems(set); !slices.Equal(got, tc.want) {
				t.Errorf("got %v\nwant %q", set.Diagnostics, tc.want)
			}
			for _, d := range set.Diagnostics {
				if d.Severity != domain.WorkflowSeverityError || d.Path != ciPath {
					t.Error(d)
				}
			}
		})
	}
}

func TestInputsOfActions(t *testing.T) {
	const composite = "inputs:\n  must: {required: true}\n  has: {required: true, default: x}\n  may: {}\n"
	for name, tc := range map[string]struct {
		runs, with string
		want       []string
	}{
		"all":                    {"{using: composite, steps: [{run: x, shell: sh}]}", "{MUST: 1, may: true}", nil},
		"missing and unknown":    {"{using: composite, steps: [{run: x, shell: sh}]}", "{other: 1}", []string{"6:15 missing_input", "7:23 unknown_input"}},
		"arguments of a script":  {"{using: node24, main: action.yml}", "{must: 1, args: x}", []string{"7:31 unknown_input"}},
		"arguments of an image":  {"{using: docker, image: action.yml}", "{must: 1, args: x, entryPoint: y}", nil},
		"expression in a needed": {"{using: composite, steps: [{run: x, shell: sh}]}", "{must: '${{ github.sha }}'}", nil},
	} {
		t.Run(name, func(t *testing.T) {
			set := read(t,
				formattest.File(ciPath, "on: push\njobs:\n  a:\n    runs-on: linux\n    steps:\n      - uses: ./x\n        with: "+tc.with+"\n"),
				formattest.File("x/action.yml", composite+"runs: "+tc.runs+"\n"))
			if got := problems(set); !slices.Equal(got, tc.want) {
				t.Errorf("got %v\nwant %q", set.Diagnostics, tc.want)
			}
			for _, d := range set.Diagnostics {
				if d.Severity != domain.WorkflowSeverityWarning {
					t.Error(d)
				}
			}
		})
	}
	t.Run("from another action", func(t *testing.T) {
		set := read(t,
			formattest.File(".github/actions/a/action.yml", "runs:\n  using: composite\n  steps:\n    - uses: ./x\n"),
			formattest.File("x/action.yml", composite+"runs: {using: composite, steps: [{run: x, shell: sh}]}\n"))
		if d := formattest.Diagnostic(t, set.Diagnostics, domain.WorkflowMissingInput); d.Path != ".github/actions/a/action.yml" || d.Line != 4 || d.Column != 13 || !strings.Contains(d.Message, `"must"`) {
			t.Error(d)
		}
	})
}

func TestMatchSkips(t *testing.T) {
	set := workflow(t, "on: {push: {branches: [main], tags: [v1]}, pull_request: , schedule: [{cron: '0 1 * * *'}], workflow_dispatch: }\njobs: {a: {runs-on: linux, steps: [run: x]}}")
	if len(set.Diagnostics) > 0 {
		t.Fatal(set.Diagnostics)
	}
	push := domain.WorkflowEvent{Kind: domain.WorkflowEventPush, Branch: "main"}
	pr := domain.WorkflowEvent{Kind: domain.WorkflowEventPullRequest, Branch: "main", Activity: "opened"}
	tag := domain.WorkflowEvent{Kind: domain.WorkflowEventTag, Tag: "v1"}
	other := domain.WorkflowEvent{Kind: domain.WorkflowEventPush, Branch: "other"}
	schedule := domain.WorkflowEvent{Kind: domain.WorkflowEventSchedule}
	manual := domain.WorkflowEvent{Kind: domain.WorkflowEventManual}
	for _, tc := range []struct {
		event   domain.WorkflowEvent
		message string
		matched bool
		reason  string
	}{
		{push, "fix: a thing", true, ""},
		{push, "docs: x [skip ci]", false, "[skip ci]"},
		{push, "docs: x\n\nText. [CI Skip] more", false, "[ci skip]"},
		{push, "[no ci]", false, "[no ci]"},
		{push, "[Skip Actions]", false, "[skip actions]"},
		{push, "[ACTIONS SKIP]", false, "[actions skip]"},
		{push, "skip ci", true, ""},
		{push, "[skip  ci] [skip-ci]", true, ""},
		{pr, "x [skip ci]", false, "[skip ci]"},
		{tag, "x [skip ci]", false, "[skip ci]"},
		{other, "x [skip ci]", false, ""}, // no trigger fits
		{schedule, "x [skip ci]", true, ""},
		{manual, "x [skip ci]", true, ""},
	} {
		tc.event.CommitMessage = tc.message
		m := New().Match(&set.Plans[0], tc.event)
		if m.Matched != tc.matched || (m.Trigger != nil) != tc.matched || (m.SkipReason != "") != (tc.reason != "") || !strings.Contains(m.SkipReason, tc.reason) {
			t.Errorf("%s with %q: %+v", tc.event.Kind, tc.message, m)
		}
	}
}
