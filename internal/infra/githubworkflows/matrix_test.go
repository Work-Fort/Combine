package githubworkflows

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/workflowformat/formattest"
)

// matrixJob returns a workflow with a matrix, whose lines start at line 6.
func matrixJob(lines ...string) string {
	return "on: push\njobs:\n  a:\n    strategy:\n      matrix:\n        " + strings.Join(lines, "\n        ") +
		"\n    runs-on: linux\n    steps: [run: x]\n"
}

func dataText(v domain.WorkflowData) string {
	var parts []string
	switch v.Kind {
	case domain.WorkflowDataList:
		for _, i := range v.Items {
			parts = append(parts, dataText(i))
		}
		return "[" + strings.Join(parts, " ") + "]"
	case domain.WorkflowDataObject:
		return "{" + jobText(v.Fields) + "}"
	}
	return v.Scalar.Text
}

func jobText(fields []domain.WorkflowField) string {
	var parts []string
	for _, f := range fields {
		parts = append(parts, f.Name+"="+dataText(f.WorkflowData))
	}
	return strings.Join(parts, " ")
}

func TestMatrixJobs(t *testing.T) {
	for name, tc := range map[string]struct {
		matrix []string
		want   []string
	}{
		"order": {[]string{"version: [10, 12]", "os: [x, y]"}, []string{"version=10 os=x", "version=10 os=y", "version=12 os=x", "version=12 os=y"}},
		// The two examples in GitHub's documentation.
		"include": {
			[]string{"fruit: [apple, pear]", "animal: [cat, dog]", "include:", "  - color: green", "  - {color: pink, animal: cat}", "  - {fruit: apple, shape: circle}", "  - fruit: banana", "  - {fruit: banana, animal: cat}"},
			[]string{
				"fruit=apple animal=cat color=pink shape=circle", "fruit=apple animal=dog color=green shape=circle",
				"fruit=pear animal=cat color=pink", "fruit=pear animal=dog color=green", "fruit=banana", "fruit=banana animal=cat",
			},
		},
		"exclude": {
			[]string{"os: [mac, win]", "version: [12, 14, 16]", "env: [staging, production]", "exclude:", "  - {os: mac, version: 12, env: production}", "  - {os: win, version: 16}"},
			[]string{
				"os=mac version=12 env=staging", "os=mac version=14 env=staging", "os=mac version=14 env=production", "os=mac version=16 env=staging", "os=mac version=16 env=production",
				"os=win version=12 env=staging", "os=win version=12 env=production", "os=win version=14 env=staging", "os=win version=14 env=production",
			},
		},
		"only include":         {[]string{"include: [{a: 1}, {a: 1, b: 2}]"}, []string{"a=1", "a=1 b=2"}},
		"include after all":    {[]string{"exclude: [{a: 1}]", "include: [{a: 1, b: 2}]", "a: [1]"}, []string{"a=1 b=2"}},
		"everything excluded":  {[]string{"a: [1, 2]", "exclude: [{a: 1}, {a: 2}]"}, nil},
		"case of keys":         {[]string{"OS: [x, y]", "exclude: [{os: X}]"}, []string{"OS=y"}},
		"loose types":          {[]string{`a: ["1", 2, true, x]`, `exclude: [{a: 1.0}, {a: "2"}]`}, []string{"a=x"}}, // true is 1
		"texts aren't numbers": {[]string{`a: ["1.0"]`, `exclude: [{a: "1"}]`}, []string{"a=1.0"}},
		"part of an object":    {[]string{"a: [{v: 1, w: 2}, {v: 1, w: 3}, {v: 2}]", "exclude: [{a: {v: 1, w: 3}}, {a: {v: 2}}]"}, []string{"a={v=1 w=2}"}},
		"lists":                {[]string{"r: [[self-hosted, x64], [self-hosted, arm]]", "exclude: [{r: [self-hosted, arm]}]"}, []string{"r=[self-hosted x64]"}},
		"missing is null":      {[]string{"a: [{v: 1}, {w: 1}]", "exclude: [{a: {v: null}}]"}, []string{"a={v=1}"}},
		"expression kept":      {[]string{"a: [x, '${{ inputs.x }}']", "include: [{b: '${{ github.sha }}'}]"}, []string{"a=x b=${{ github.sha }}", "a=${{ inputs.x }} b=${{ github.sha }}"}},
		"decided without it":   {[]string{"a: [x, '${{ inputs.x }}']", "b: [1, 2]", "exclude: [{a: q, b: 9}, {a: q, b: 1}, {b: 1}]"}, []string{"a=x b=2", "a=${{ inputs.x }} b=2"}},
	} {
		t.Run(name, func(t *testing.T) {
			set := workflow(t, matrixJob(tc.matrix...))
			m := set.Plans[0].Jobs[0].Matrix
			var got []string
			for _, j := range m.Jobs {
				got = append(got, jobText(j.Values))
			}
			if !m.Expanded || !slices.Equal(got, tc.want) || len(set.Diagnostics) > 0 {
				t.Errorf("expanded %v: got %q\nwant %q\n%v", m.Expanded, got, tc.want, set.Diagnostics)
			}
		})
	}
}

func TestMatrixDiagnostics(t *testing.T) {
	for name, tc := range map[string]struct {
		matrix []string
		want   []string
	}{
		"dynamic axis":              {[]string{"os: ${{ fromJSON(inputs.x) }}", "b: [1]"}, []string{"6:13 unresolved_expression"}},
		"dynamic include":           {[]string{"os: [x]", "include: ${{ fromJSON(inputs.x) }}"}, []string{"7:18 unresolved_expression"}},
		"dynamic entry":             {[]string{"include: ['${{ inputs.x }}']"}, []string{"6:19 unresolved_expression"}},
		"dynamic key":               {[]string{"${{ insert }}: x", "exclude: [{a: 1}]"}, []string{"6:9 malformed", "6:9 unresolved_expression"}},
		"exclude by expression":     {[]string{"a: [x]", "exclude: [{a: '${{ inputs.x }}'}]"}, []string{"7:23 unresolved_expression"}},
		"exclude of an expression":  {[]string{"a: ['${{ inputs.x }}']", "exclude: [{a: x}]"}, []string{"6:13 unresolved_expression"}},
		"include to an expression":  {[]string{"a: ['${{ inputs.x }}']", "include: [{a: x, b: 1}]"}, []string{"6:13 unresolved_expression"}},
		"unknown key to exclude":    {[]string{"a: [x]", "exclude: [{b: x}]"}, []string{"7:20 malformed"}},
		"unknown key, dynamic axis": {[]string{"a: ${{ inputs.x }}", "exclude: [{b: x}]"}, []string{"6:12 unresolved_expression", "7:20 malformed"}},
		"empty entry":               {[]string{"a: [x]", "exclude: [{}]"}, []string{"7:19 malformed"}},
		"empty axis":                {[]string{"a: []"}, []string{"6:9 malformed"}},
		"no axis":                   {[]string{"include: []"}, []string{"5:7 malformed"}},
		"the same axis":             {[]string{"a: [x]", "A: [y]"}, []string{"7:9 duplicate_key"}},
		"no list":                   {[]string{"a: x"}, []string{"6:9 malformed"}},
	} {
		t.Run(name, func(t *testing.T) {
			set := workflow(t, matrixJob(tc.matrix...))
			if got := problems(set); !slices.Equal(got, tc.want) {
				t.Errorf("got %v\nwant %q", set.Diagnostics, tc.want)
			}
			if m := set.Plans[0].Jobs[0].Matrix; m.Expanded || len(m.Jobs) > 0 {
				t.Errorf("it was expanded: %+v", m.Jobs)
			}
		})
	}
	for name, matrix := range map[string]string{"expression": "'${{ fromJSON(inputs.x) }}'", "text": "x", "nothing": "", "list": "[a]"} {
		set := workflow(t, job("runs-on: linux", "strategy: {matrix: "+matrix+"}"))
		m := set.Plans[0].Jobs[0].Matrix
		if len(set.Diagnostics) != 1 || m.Expanded || (set.Diagnostics[0].Code == domain.WorkflowUnresolvedExpression) != (name == "expression") {
			t.Errorf("%s: %v", name, set.Diagnostics)
		}
	}
	// Without a matrix there is nothing to expand.
	if set := workflow(t, job("runs-on: linux", "strategy: {fail-fast: false}")); len(set.Diagnostics) > 0 {
		t.Error(set.Diagnostics)
	}
}

func numbers(n int) string {
	var out []string
	for i := range n {
		out = append(out, fmt.Sprint(i))
	}
	return "[" + strings.Join(out, ", ") + "]"
}

func TestMatrixLimits(t *testing.T) {
	var bomb, sieve, wide []string
	for i := range 40 {
		bomb = append(bomb, fmt.Sprintf("a%d: %s", i, numbers(10))) // 10^40 jobs
		sieve = append(sieve, fmt.Sprintf("a%d: [0, 1]", i))
	}
	sieve = append(sieve, "x: [1]", "exclude: [{a39: 0}, {x: 1}]") // 2^40 combinations and no job
	for i := range 1000 {
		wide = append(wide, fmt.Sprintf("a%d: [0]", i))
	}
	wide = append(wide, "x: "+numbers(200))
	for name, tc := range map[string]struct {
		matrix []string
		code   domain.WorkflowDiagnosticCode // or empty
	}{
		"at the limit":          {[]string{"a: " + numbers(256)}, ""},
		"over the limit":        {[]string{"a: " + numbers(257)}, domain.WorkflowLimitExceeded},
		"include over it":       {[]string{"a: " + numbers(256), "include: [{a: x}]"}, domain.WorkflowLimitExceeded},
		"exclude back under it": {[]string{"a: " + numbers(20), "b: " + numbers(20), "exclude: [{a: 0}, {a: 1}, {a: 2}, {a: 3}, {a: 4}, {a: 5}, {a: 6}, {a: 7}]"}, ""},
		"bomb":                  {bomb, domain.WorkflowLimitExceeded},
		"all excluded":          {sieve, domain.WorkflowLimitExceeded},
		"too many values":       {wide, domain.WorkflowLimitExceeded},
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			set := workflow(t, matrixJob(tc.matrix...))
			m := set.Plans[0].Jobs[0].Matrix
			if tc.code == "" {
				if !m.Expanded || len(set.Diagnostics) > 0 {
					t.Errorf("expanded %v, %v", m.Expanded, set.Diagnostics)
				}
			} else if got := problems(set); m.Expanded || len(m.Jobs) > 0 || !slices.Equal(got, []string{"5:7 " + string(tc.code)}) || set.Diagnostics[0].Severity != domain.WorkflowSeverityError {
				t.Errorf("%d jobs, %v", len(m.Jobs), set.Diagnostics)
			}
			if d := time.Since(start); d > 10*time.Second {
				t.Errorf("it took %v", d)
			}
		})
	}
	set, err := New().Read(t.Context(), formattest.NewTree(formattest.File(ciPath, matrixJob("a: [1, 2, 3]"))), domain.WorkflowLimits{MaxMatrixJobs: 2})
	if err != nil {
		t.Fatal(err)
	}
	if d := formattest.Diagnostic(t, set.Diagnostics, domain.WorkflowLimitExceeded); !strings.Contains(d.Message, "more than 2 jobs") {
		t.Error(d)
	}
}

// A runner that no job of the matrix has isn't a problem.
func TestMatrixRunnerExcluded(t *testing.T) {
	set := workflow(t, job("strategy: {matrix: {os: [ubuntu-latest, macos-14], v: [1], exclude: [{os: macos-14}]}}", "runs-on: ${{ matrix.os }}"))
	if len(set.Diagnostics) > 0 {
		t.Error(set.Diagnostics)
	}
}

func TestScalarTypes(t *testing.T) {
	set := workflow(t, matrixJob(`a: [1, -2.5e3, 0x1F, 010, .inf, "1", '1', 1_000, 2026-12-30, true, True, "true", yes, null, ~, "", !!str 1, '${{ inputs.x }}']`))
	var got []string
	for _, v := range set.Plans[0].Jobs[0].Matrix.Axes[0].Items {
		got = append(got, string(v.Scalar.Type))
	}
	want := strings.Fields("number number number number number text text text text boolean boolean text text null null text text")
	if !slices.Equal(got, append(want, "")) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}
