package githubworkflows

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Work-Fort/Combine/internal/domain"
	"go.yaml.in/yaml/v3"
)

// diagnostics collects the diagnostics of a commit, each one once: a value that is used
// several times through an alias has the same problem every time.
type diagnostics struct {
	limit int
	seen  map[domain.WorkflowDiagnostic]bool
	list  []domain.WorkflowDiagnostic
	full  bool
}

func newDiagnostics(limit int) *diagnostics {
	return &diagnostics{limit: limit, seen: map[domain.WorkflowDiagnostic]bool{}}
}

func (d *diagnostics) addf(at domain.WorkflowLocation, severity domain.WorkflowSeverity, code domain.WorkflowDiagnosticCode, format string, args ...any) {
	if d.full {
		return
	}
	diag := domain.WorkflowDiagnostic{WorkflowLocation: at, Severity: severity, Code: code, Message: fmt.Sprintf(format, args...)}
	if d.seen[diag] {
		return
	}
	// The last place is for the one that says that there are more.
	if len(d.list) >= d.limit-1 {
		d.full = true
		diag = domain.WorkflowDiagnostic{
			WorkflowLocation: at, Severity: domain.WorkflowSeverityError, Code: domain.WorkflowDiagnosticsIncomplete,
			Message: fmt.Sprintf("there are more than %d diagnostics; the others are left out", d.limit-1),
		}
	}
	d.seen[diag] = true
	d.list = append(d.list, diag)
}

func (d *diagnostics) sorted() []domain.WorkflowDiagnostic {
	slices.SortStableFunc(d.list, func(a, b domain.WorkflowDiagnostic) int {
		return cmp.Or(
			strings.Compare(a.Path, b.Path), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Column, b.Column),
			strings.Compare(string(a.Code), string(b.Code)), strings.Compare(a.Message, b.Message),
		)
	})
	return d.list
}

// short quotes a text of a file for a message.
func short(s string) string {
	const most = 80
	if len(s) > most {
		cut := most
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut] + "…"
	}
	return strconv.Quote(s)
}

// document is one YAML file while it is parsed.
type document struct {
	*diagnostics
	file  domain.WorkflowFile
	lines []string
	// limits are set by root. matrixValues and matrixSteps count what the matrices of
	// the file use of them.
	limits                    domain.WorkflowLimits
	matrixValues, matrixSteps int
	// places has the results of inside.
	places map[scalarOffset]domain.WorkflowLocation
}

type scalarOffset struct {
	scalar *yaml.Node
	offset int
}

func newDocument(d *diagnostics, file domain.WorkflowFile) *document {
	return &document{diagnostics: d, file: file, lines: strings.Split(string(file.Raw), "\n"), places: map[scalarOffset]domain.WorkflowLocation{}}
}

func (d *document) at(n *yaml.Node) domain.WorkflowLocation {
	return domain.WorkflowLocation{Path: d.file.Path, Line: max(n.Line, 1), Column: max(n.Column, 1)}
}

func (d *document) failf(n *yaml.Node, code domain.WorkflowDiagnosticCode, format string, args ...any) {
	d.addf(d.at(n), domain.WorkflowSeverityError, code, format, args...)
}

func (d *document) warnf(n *yaml.Node, code domain.WorkflowDiagnosticCode, format string, args ...any) {
	d.addf(d.at(n), domain.WorkflowSeverityWarning, code, format, args...)
}

var yamlErrorLine = regexp.MustCompile(`line (\d+)`)

// root parses the file and checks its size with all aliases expanded. It returns nil,
// with a diagnostic, if nothing in the file can be used.
func (d *document) root(limits domain.WorkflowLimits) *yaml.Node {
	d.limits = limits
	start := domain.WorkflowLocation{Path: d.file.Path, Line: 1, Column: 1}
	dec := yaml.NewDecoder(bytes.NewReader(d.file.Raw))
	var doc, second yaml.Node
	err := dec.Decode(&doc)
	if errors.Is(err, io.EOF) || err == nil && len(doc.Content) == 0 {
		d.addf(start, domain.WorkflowSeverityError, domain.WorkflowMalformed, "the file is empty")
		return nil
	}
	if err != nil {
		d.yamlError(err)
		return nil
	}
	if err := dec.Decode(&second); err == nil {
		d.failf(&second, domain.WorkflowMalformed, "the file has more than one YAML document")
		return nil
	} else if !errors.Is(err, io.EOF) {
		d.yamlError(err)
		return nil
	}
	e := expansion{limits: limits}
	if n, why := e.check(doc.Content[0], 0, 0); n != nil {
		d.failf(n, domain.WorkflowExcessiveExpansion, "%s", why)
		return nil
	}
	root := resolve(doc.Content[0])
	if root.Kind != yaml.MappingNode {
		d.failf(root, domain.WorkflowMalformed, "the file must be a mapping")
		return nil
	}
	return root
}

func (d *document) yamlError(err error) {
	at := domain.WorkflowLocation{Path: d.file.Path, Line: 1, Column: 1}
	if m := yamlErrorLine.FindStringSubmatch(err.Error()); m != nil {
		if line, convErr := strconv.Atoi(m[1]); convErr == nil {
			at.Line = min(max(line, 1), len(d.lines))
		}
	}
	d.addf(at, domain.WorkflowSeverityError, domain.WorkflowMalformed, "the YAML can't be parsed: %s", strings.TrimPrefix(err.Error(), "yaml: "))
}

// expansion counts the values of a document as if every alias were written out. It
// stops at the limits, so it is quick for a document that would expand to billions.
type expansion struct {
	limits domain.WorkflowLimits
	nodes  int
	bytes  int64
}

// check returns the node at which a limit is exceeded, or nil.
func (e *expansion) check(n *yaml.Node, depth, aliases int) (*yaml.Node, string) {
	e.nodes++
	e.bytes += int64(len(n.Value))
	switch {
	case e.nodes > e.limits.MaxExpandedNodes:
		return n, fmt.Sprintf("the file has more than %d values with its aliases expanded", e.limits.MaxExpandedNodes)
	case e.bytes > e.limits.MaxExpandedBytes:
		return n, fmt.Sprintf("the file has more than %d bytes of text with its aliases expanded", e.limits.MaxExpandedBytes)
	case depth > e.limits.MaxDepth:
		return n, fmt.Sprintf("values are nested deeper than %d levels", e.limits.MaxDepth)
	}
	if n.Kind == yaml.AliasNode {
		if aliases >= e.limits.MaxAliasDepth {
			return n, fmt.Sprintf("aliases are nested deeper than %d levels", e.limits.MaxAliasDepth)
		}
		if at, why := e.check(n.Alias, depth, aliases+1); at != nil {
			return n, why // where the document uses it
		}
		return nil, ""
	}
	for _, c := range n.Content {
		if at, why := e.check(c, depth+1, aliases); at != nil {
			return at, why
		}
	}
	return nil, ""
}

// resolve follows an alias. An alias never names another alias.
func resolve(n *yaml.Node) *yaml.Node {
	if n.Kind == yaml.AliasNode {
		return n.Alias
	}
	return n
}

func isNull(n *yaml.Node) bool {
	n = resolve(n)
	return n.Kind == yaml.ScalarNode && n.Tag == "!!null"
}

func isScalar(n *yaml.Node) bool { return resolve(n).Kind == yaml.ScalarNode }

// field is one entry of a mapping.
type field struct {
	name string
	key  *yaml.Node
	val  *yaml.Node
}

// fields returns the entries of a mapping. Null is an empty one.
func (d *document) fields(n *yaml.Node, what string) []field {
	n = resolve(n)
	if isNull(n) {
		return nil
	}
	if n.Kind != yaml.MappingNode {
		d.failf(n, domain.WorkflowMalformed, "%s must be a mapping", what)
		return nil
	}
	seen := make(map[string]bool, len(n.Content)/2)
	var out []field
	for i := 0; i+1 < len(n.Content); i += 2 {
		key := resolve(n.Content[i])
		if key.Kind != yaml.ScalarNode {
			d.failf(key, domain.WorkflowMalformed, "a key of %s must be a text", what)
			continue
		}
		if seen[key.Value] {
			d.failf(key, domain.WorkflowDuplicateKey, "%s has the key %s twice", what, short(key.Value))
			continue
		}
		seen[key.Value] = true
		out = append(out, field{key.Value, key, resolve(n.Content[i+1])})
	}
	return out
}

func (d *document) unknown(f field, what string) {
	d.failf(f.key, domain.WorkflowUnknownKey, "%s has no key %s", what, short(f.name))
}

func (d *document) unsupported(f field, what string) {
	d.failf(f.key, domain.WorkflowUnsupportedKey, "%s of %s isn't supported", short(f.name), what)
}

// items returns the entries of a list. A single scalar is a list of one.
func (d *document) items(n *yaml.Node, what string) []*yaml.Node {
	n = resolve(n)
	switch {
	case isNull(n):
		return nil
	case n.Kind == yaml.ScalarNode:
		return []*yaml.Node{n}
	}
	return d.list(n, what)
}

// list returns the entries of a list.
func (d *document) list(n *yaml.Node, what string) []*yaml.Node {
	n = resolve(n)
	if isNull(n) {
		return nil
	}
	if n.Kind != yaml.SequenceNode {
		d.failf(n, domain.WorkflowMalformed, "%s must be a list", what)
		return nil
	}
	out := make([]*yaml.Node, len(n.Content))
	for i, c := range n.Content {
		out[i] = resolve(c)
	}
	return out
}

// value returns a scalar and checks its expressions for a place.
func (d *document) value(n *yaml.Node, in place) domain.WorkflowValue {
	n = resolve(n)
	v := domain.WorkflowValue{Location: d.at(n)}
	if isNull(n) {
		v.Type = domain.WorkflowValueNull
		return v
	}
	if n.Kind != yaml.ScalarNode {
		d.failf(n, domain.WorkflowMalformed, "%s must be a single value", in.name)
		return v
	}
	v.Text = n.Value
	if v.Dynamic = d.checkTemplate(n, in); !v.Dynamic {
		v.Type = scalarType(n)
	}
	return v
}

// yamlNumber is a number in the core schema of YAML 1.2, which GitHub uses. The parser
// also takes others, such as 1_000.
var yamlNumber = regexp.MustCompile(`^(?:[-+]?(?:\.[0-9]+|[0-9]+(?:\.[0-9]*)?)(?:[eE][-+]?[0-9]+)?|0x[0-9a-fA-F]+|0o[0-7]+|[-+]?\.(?:inf|Inf|INF)|\.(?:nan|NaN|NAN))$`)

func scalarType(n *yaml.Node) domain.WorkflowValueType {
	const notPlain = yaml.SingleQuotedStyle | yaml.DoubleQuotedStyle | yaml.LiteralStyle | yaml.FoldedStyle
	switch {
	case n.Tag == "!!bool":
		return domain.WorkflowValueBoolean
	case n.Tag != "!!str" && n.Style&notPlain == 0 && yamlNumber.MatchString(n.Value):
		return domain.WorkflowValueNumber
	}
	return domain.WorkflowValueText
}

// text returns a scalar in a place without expressions.
func (d *document) text(n *yaml.Node, what string) string {
	return d.value(n, place{name: what}).Text
}

func (d *document) boolean(n *yaml.Node, what string) bool {
	switch s := d.text(n, what); s {
	case "true":
		return true
	case "false", "":
	default:
		d.failf(n, domain.WorkflowMalformed, "%s must be true or false", what)
	}
	return false
}

// variables returns a mapping of names to scalars.
func (d *document) variables(n *yaml.Node, in place) []domain.WorkflowVariable {
	var out []domain.WorkflowVariable
	for _, f := range d.fields(n, in.name) {
		out = append(out, domain.WorkflowVariable{Name: f.name, WorkflowValue: d.value(f.val, in)})
	}
	return out
}

func (d *document) values(nodes []*yaml.Node, in place) []domain.WorkflowValue {
	var out []domain.WorkflowValue
	for _, n := range nodes {
		out = append(out, d.value(n, in))
	}
	return out
}

func (d *document) data(n *yaml.Node, in place) domain.WorkflowData {
	n = resolve(n)
	switch n.Kind {
	case yaml.SequenceNode:
		out := domain.WorkflowData{Kind: domain.WorkflowDataList}
		for _, c := range n.Content {
			out.Items = append(out.Items, d.data(c, in))
		}
		return out
	case yaml.MappingNode:
		out := domain.WorkflowData{Kind: domain.WorkflowDataObject}
		for _, f := range d.fields(n, in.name) {
			out.Fields = append(out.Fields, domain.WorkflowField{Name: f.name, WorkflowData: d.data(f.val, in)})
		}
		return out
	}
	return domain.WorkflowData{Kind: domain.WorkflowDataScalar, Scalar: d.value(n, in)}
}

// addInsidef adds a diagnostic for a byte in a scalar. It looks for each place only once,
// and only for a diagnostic, because that reads the line, which can be long.
func (d *document) addInsidef(n *yaml.Node, offset int, severity domain.WorkflowSeverity, code domain.WorkflowDiagnosticCode, format string, args ...any) {
	if d.full {
		return
	}
	key := scalarOffset{n, offset}
	at, ok := d.places[key]
	if !ok {
		at = d.inside(n, offset)
		d.places[key] = at
	}
	d.addf(at, severity, code, format, args...)
}

// inside returns where the byte at an offset of a scalar's value is in the file. It is
// the start of the scalar if that can't be told, as in folded texts.
func (d *document) inside(n *yaml.Node, offset int) domain.WorkflowLocation {
	at := d.at(n)
	before, line := n.Value[:offset], n.Value
	switch {
	case n.Style&yaml.LiteralStyle != 0:
		nl := strings.LastIndexByte(before, '\n') + 1
		number := n.Line + 1 + strings.Count(before, "\n")
		line, _, _ = strings.Cut(line[nl:], "\n")
		if number > len(d.lines) {
			return at
		}
		raw := strings.TrimSuffix(d.lines[number-1], "\r")
		indent, ok := strings.CutSuffix(raw, line)
		if !ok {
			return at
		}
		at.Line, at.Column = number, utf8.RuneCountInString(indent)+utf8.RuneCountInString(before[nl:])+1
	case n.Style&yaml.FoldedStyle == 0 && n.Line >= 1 && n.Line <= len(d.lines):
		if n.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle) != 0 {
			at.Column++
		}
		raw := []rune(d.lines[n.Line-1])
		if at.Column-1 > len(raw) || !strings.HasPrefix(string(raw[at.Column-1:]), line) {
			return d.at(n)
		}
		at.Column += utf8.RuneCountInString(before)
	}
	return at
}
