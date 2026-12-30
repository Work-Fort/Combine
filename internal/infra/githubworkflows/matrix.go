package githubworkflows

import (
	"math"
	"strconv"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
	"go.yaml.in/yaml/v3"
)

// maxMatrixSteps is the most combinations and comparisons for the matrices of one file.
// Without it, a matrix that excludes everything would never reach its limit of jobs.
const maxMatrixSteps = 250_000

// expandMatrix sets the jobs of a matrix that was read, or says why it can't.
func (d *document) expandMatrix(f field, m *domain.WorkflowMatrix) {
	if m.Dynamic.Dynamic {
		d.unresolvedMatrix(m.Dynamic.Location)
		return
	}
	if m.Dynamic.Text != "" || !d.checkMatrix(f) {
		return
	}
	x := newMatrixExpansion(m, d.limits.MaxMatrixJobs, d.limits.MaxExpandedNodes-d.matrixValues, maxMatrixSteps-d.matrixSteps)
	result := x.run()
	d.matrixValues += x.values
	d.matrixSteps += x.steps
	switch result {
	case matrixDone:
		m.Expanded, m.Jobs = true, x.jobs
	case matrixUnresolved:
		d.unresolvedMatrix(x.unknown)
	case matrixTooManyJobs:
		d.failf(f.key, domain.WorkflowLimitExceeded, "the matrix makes more than %d jobs", d.limits.MaxMatrixJobs)
	case matrixTooManyValues:
		d.failf(f.key, domain.WorkflowLimitExceeded, "the jobs of the matrices in this file have more than %d values", d.limits.MaxExpandedNodes)
	case matrixTooManySteps:
		d.failf(f.key, domain.WorkflowLimitExceeded, "the matrices in this file have too many combinations to compare with include and exclude")
	}
}

func (d *document) unresolvedMatrix(at domain.WorkflowLocation) {
	d.addf(at, domain.WorkflowSeverityWarning, domain.WorkflowUnresolvedExpression, "the jobs of the matrix are only known during a run")
}

func hasExpression(n *yaml.Node) bool { return strings.Contains(n.Value, "${{") }

// checkMatrix reports whether a matrix can be expanded. What strategy has already
// reported gets no second diagnostic.
func (d *document) checkMatrix(f field) bool {
	if f.val.Kind != yaml.MappingNode && !isNull(f.val) {
		return false
	}
	// openKeys says that a run may add axes.
	ok, found, openKeys := true, false, false
	unresolved := func(n *yaml.Node) {
		ok = false
		d.unresolvedMatrix(d.at(n))
	}
	axes := map[string]bool{}
	fields := d.fields(f.val, "matrix")
	for _, a := range fields {
		switch {
		case hasExpression(a.key):
			unresolved(a.key)
			found, openKeys = true, true
			continue
		case a.name == "include":
			found = found || a.val.Kind != yaml.SequenceNode || len(a.val.Content) > 0
			continue
		case a.name == "exclude":
			continue
		}
		found = true
		name := strings.ToLower(a.name)
		if axes[name] {
			ok = false
			d.failf(a.key, domain.WorkflowDuplicateKey, "matrix has the key %s twice", short(a.name))
		}
		axes[name] = true
		switch {
		case isScalar(a.val) && hasExpression(a.val):
			unresolved(a.val)
		case a.val.Kind != yaml.SequenceNode:
			ok = false
		case len(a.val.Content) == 0:
			ok = false
			d.failf(a.key, domain.WorkflowMalformed, "%s of a matrix has no values", short(a.name))
		}
	}
	for _, a := range fields {
		if a.name != "include" && a.name != "exclude" {
			continue
		}
		if isScalar(a.val) && hasExpression(a.val) {
			unresolved(a.val)
			continue
		}
		if a.val.Kind != yaml.SequenceNode {
			ok = false
			continue
		}
		for _, item := range d.list(a.val, a.name) {
			if isScalar(item) && hasExpression(item) {
				unresolved(item)
				continue
			}
			if item.Kind != yaml.MappingNode {
				ok = false
				continue
			}
			keys := d.fields(item, "strategy")
			if len(keys) == 0 {
				ok = false
				d.failf(item, domain.WorkflowMalformed, "an entry of %s is empty", a.name)
			}
			for _, k := range keys {
				if hasExpression(k.key) {
					unresolved(k.key)
				} else if a.name == "exclude" && !openKeys && !axes[strings.ToLower(k.name)] {
					ok = false
					d.failf(k.key, domain.WorkflowMalformed, "the matrix has no %s to exclude", short(k.name))
				}
			}
		}
	}
	if !found {
		ok = false
		d.failf(f.key, domain.WorkflowMalformed, "the matrix has no values")
	}
	return ok
}

type matrixResult int

const (
	matrixDone matrixResult = iota
	matrixUnresolved
	matrixTooManyJobs
	matrixTooManyValues
	matrixTooManySteps
)

// matrixFilter is an entry of include or exclude.
type matrixFilter struct {
	// axes are the values that a combination must have.
	axes []matrixAxisFilter
	// extra are the values of include that aren't in an axis.
	extra []domain.WorkflowField
	used  bool
}

type matrixAxisFilter struct {
	axis  int // its number
	field domain.WorkflowField
}

// matrixExpansion does the same as GitHub's MatrixBuilder:
// https://github.com/actions/runner/blob/main/src/Sdk/WorkflowParser/Conversion/MatrixBuilder.cs
type matrixExpansion struct {
	axes                         []domain.WorkflowField
	include, exclude             []matrixFilter
	maxJobs, maxValues, maxSteps int
	jobs                         []domain.WorkflowMatrixJob
	values, steps                int
	// unknown is the expression that the last comparison would have needed.
	unknown domain.WorkflowLocation
}

func newMatrixExpansion(m *domain.WorkflowMatrix, maxJobs, maxValues, maxSteps int) *matrixExpansion {
	x := &matrixExpansion{axes: m.Axes, maxJobs: maxJobs, maxValues: maxValues, maxSteps: maxSteps}
	index := make(map[string]int, len(m.Axes))
	for i, a := range m.Axes {
		index[strings.ToLower(a.Name)] = i
	}
	filters := func(items []domain.WorkflowData) []matrixFilter {
		out := make([]matrixFilter, len(items))
		for i, item := range items {
			for _, f := range item.Fields {
				if axis, ok := index[strings.ToLower(f.Name)]; ok {
					out[i].axes = append(out[i].axes, matrixAxisFilter{axis, f})
				} else {
					out[i].extra = append(out[i].extra, f)
				}
			}
		}
		return out
	}
	x.include, x.exclude = filters(m.Include), filters(m.Exclude)
	return x
}

func (x *matrixExpansion) run() matrixResult {
	// at has the place in each axis. The last axis changes first.
	at := make([]int, len(x.axes))
	for more := len(x.axes) > 0; more; more = x.next(at) {
		if x.steps++; x.steps > x.maxSteps {
			return matrixTooManySteps
		}
		excluded, result := x.excluded(at)
		if result != matrixDone {
			return result
		}
		if excluded {
			continue
		}
		if len(x.jobs) >= x.maxJobs {
			return matrixTooManyJobs
		}
		values := make([]domain.WorkflowField, 0, min(len(x.axes), x.maxValues-x.values+1))
		for i, a := range x.axes {
			if len(values) > x.maxValues-x.values {
				return matrixTooManyValues
			}
			values = append(values, domain.WorkflowField{Name: a.Name, WorkflowData: a.Items[at[i]]})
		}
		extra := map[string]int{} // places in values
		for i := range x.include {
			f := &x.include[i]
			switch x.matches(f, at) {
			case unknown:
				return x.undecided()
			case no:
				continue
			}
			f.used = true
			for _, v := range f.extra {
				x.steps++
				name := strings.ToLower(v.Name)
				if place, ok := extra[name]; ok {
					values[place].WorkflowData = v.WorkflowData
					continue
				}
				extra[name] = len(values)
				values = append(values, v)
			}
		}
		if result := x.add(values); result != matrixDone {
			return result
		}
	}
	for _, f := range x.include {
		if f.used {
			continue
		}
		if len(x.jobs) >= x.maxJobs {
			return matrixTooManyJobs
		}
		var values []domain.WorkflowField
		for _, a := range f.axes {
			values = append(values, a.field)
		}
		if result := x.add(append(values, f.extra...)); result != matrixDone {
			return result
		}
	}
	return matrixDone
}

func (x *matrixExpansion) next(at []int) bool {
	for i := len(at) - 1; i >= 0; i-- {
		if at[i]++; at[i] < len(x.axes[i].Items) {
			return true
		}
		at[i] = 0
	}
	return false
}

func (x *matrixExpansion) add(values []domain.WorkflowField) matrixResult {
	if x.values += len(values); x.values > x.maxValues {
		return matrixTooManyValues
	}
	x.jobs = append(x.jobs, domain.WorkflowMatrixJob{Values: values})
	return matrixDone
}

func (x *matrixExpansion) excluded(at []int) (bool, matrixResult) {
	open := false
	for i := range x.exclude {
		switch x.matches(&x.exclude[i], at) {
		case yes:
			return true, matrixDone
		case unknown:
			open = true
		}
	}
	if open {
		return false, x.undecided()
	}
	return false, matrixDone
}

// undecided is the result if a comparison was unknown.
func (x *matrixExpansion) undecided() matrixResult {
	if x.steps > x.maxSteps {
		return matrixTooManySteps
	}
	return matrixUnresolved
}

// answer is what can be said without a run. A smaller one overrules a greater one.
type answer int

const (
	no answer = iota
	unknown
	yes
)

// matches compares all values of a filter that are in an axis. It is unknown when there
// are too many steps.
func (x *matrixExpansion) matches(f *matrixFilter, at []int) answer {
	out := yes
	x.steps++
	for i := range f.axes {
		a := &f.axes[i]
		if out = min(out, x.compare(&a.field.WorkflowData, &x.axes[a.axis].Items[at[a.axis]])); out == no {
			break
		}
	}
	return out
}

// compare looks for each single value of a filter at the same place in a value, which
// is nil if it doesn't exist. More fields or items in the value don't matter.
func (x *matrixExpansion) compare(filter, v *domain.WorkflowData) answer {
	if x.steps++; x.steps > x.maxSteps {
		return unknown
	}
	if v != nil && v.Kind == domain.WorkflowDataScalar && v.Scalar.Dynamic {
		x.unknown = v.Scalar.Location
		return unknown
	}
	out := yes
	switch filter.Kind {
	case domain.WorkflowDataObject:
		for i := range filter.Fields {
			f := &filter.Fields[i]
			var part *domain.WorkflowData
			if v != nil {
				for j := range v.Fields {
					x.steps++
					if strings.EqualFold(v.Fields[j].Name, f.Name) {
						part = &v.Fields[j].WorkflowData
						break
					}
				}
			}
			if out = min(out, x.compare(&f.WorkflowData, part)); out == no {
				break
			}
		}
	case domain.WorkflowDataList:
		for i := range filter.Items {
			var part *domain.WorkflowData
			if v != nil && i < len(v.Items) {
				part = &v.Items[i]
			}
			if out = min(out, x.compare(&filter.Items[i], part)); out == no {
				break
			}
		}
	default:
		if filter.Scalar.Dynamic {
			x.unknown = filter.Scalar.Location
			return unknown
		}
		value := &domain.WorkflowValue{Type: domain.WorkflowValueNull}
		if v != nil {
			if v.Kind != domain.WorkflowDataScalar {
				return no
			}
			value = &v.Scalar
		}
		if !looselyEqual(&filter.Scalar, value) {
			return no
		}
	}
	return out
}

// looselyEqual is "==" in an expression: texts are equal in any case, and values of
// different types if they are the same number.
// https://docs.github.com/en/actions/reference/workflows-and-actions/expressions#operators
func looselyEqual(a, b *domain.WorkflowValue) bool {
	if a.Type == b.Type && a.Type == domain.WorkflowValueText {
		return strings.EqualFold(a.Text, b.Text)
	}
	return number(a) == number(b)
}

// number converts a value as an expression does. NaN isn't equal to anything.
func number(v *domain.WorkflowValue) float64 {
	text := strings.TrimSpace(v.Text)
	switch {
	case v.Type == domain.WorkflowValueNull, text == "":
		return 0
	case v.Type == domain.WorkflowValueBoolean:
		if strings.EqualFold(text, "true") {
			return 1
		}
		return 0
	case !yamlNumber.MatchString(text):
		return math.NaN()
	case strings.HasPrefix(text, "0x"), strings.HasPrefix(text, "0o"):
		n, err := strconv.ParseUint(text, 0, 64)
		if err != nil {
			return math.NaN()
		}
		return float64(n)
	}
	n, err := strconv.ParseFloat(strings.Replace(strings.ToLower(text), ".inf", "inf", 1), 64)
	if err != nil && !math.IsInf(n, 0) {
		return math.NaN() // .nan
	}
	return n
}
