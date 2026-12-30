package githubworkflows

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
	"go.yaml.in/yaml/v3"
)

// Expressions are only checked, never evaluated.

// place is a part of a file, with the contexts that its expressions may use. Without
// contexts it can't have expressions.
type place struct {
	name     string
	contexts []string
	// bare says that the whole value is an expression, also without "${{ }}".
	bare bool
}

func in(name, contexts string) place {
	return place{name: name, contexts: strings.Fields(contexts)}
}

func (p place) condition() place {
	p.bare = true
	return p
}

// Where GitHub lets expressions use which contexts:
// https://docs.github.com/en/actions/reference/workflows-and-actions/contexts#context-availability
const (
	jobContexts  = "github needs strategy matrix vars inputs"
	stepContexts = "github needs strategy matrix job runner env vars secrets steps inputs"
)

var (
	inRunName         = in("run-name", "github inputs vars")
	inConcurrency     = in("concurrency", "github inputs vars")
	inEnv             = in("env", "github secrets inputs vars")
	inDefaults        = in("defaults", "github needs strategy matrix env vars inputs")
	inCallOutput      = in("an output of workflow_call", "github jobs vars inputs")
	inInputDefault    = in("the default of an input", "github inputs vars")
	inJobName         = in("the name of a job", jobContexts)
	inRunsOn          = in("runs-on", jobContexts)
	inJobConcurrency  = in("the concurrency of a job", jobContexts)
	inJobIf           = in("the condition of a job", "github needs vars inputs").condition()
	inJobEnv          = in("the env of a job", jobContexts+" secrets")
	inJobSetting      = in("a setting of a job", jobContexts)
	inJobOutput       = in("an output of a job", stepContexts)
	inJobWith         = in("the inputs of a called workflow", jobContexts)
	inJobSecret       = in("the secrets of a called workflow", jobContexts+" secrets")
	inMatrix          = in("strategy", "github needs vars inputs")
	inContainer       = in("a container", jobContexts)
	inContainerEnv    = in("the env of a container", jobContexts+" job runner env secrets")
	inStep            = in("a step", stepContexts)
	inStepIf          = in("the condition of a step", "github needs strategy matrix job runner env vars steps inputs").condition()
	actionContexts    = "github strategy matrix job runner env steps inputs"
	inActionStep      = in("a step of an action", actionContexts)
	inActionStepIf    = in("the condition of a step of an action", actionContexts).condition()
	inActionOutput    = in("an output of an action", actionContexts)
	inActionArguments = in("the arguments of an action", "github job runner env inputs")
	inActionDefault   = in("the default of an input", "github strategy matrix job runner")
)

var contextNames = []string{"github", "env", "vars", "job", "jobs", "steps", "runner", "secrets", "strategy", "matrix", "needs", "inputs"}

var functionNames = []string{"contains", "startswith", "endswith", "format", "join", "tojson", "fromjson", "hashfiles", "success", "always", "cancelled", "failure", "case"}

// checkTemplate checks the expressions of a scalar. It reports whether there are any.
func (d *document) checkTemplate(n *yaml.Node, in place) bool {
	parts, err := split(n.Value)
	if err != nil {
		d.addInsidef(n, err.offset, domain.WorkflowSeverityError, domain.WorkflowMalformedExpression, "%s", err.why)
		return true
	}
	dynamic := false
	for _, p := range parts {
		if !p.expression {
			continue
		}
		dynamic = true
		d.checkExpression(n, p, in)
	}
	if in.bare && !dynamic && n.Value != "" {
		dynamic = true
		d.checkExpression(n, part{text: n.Value, expression: true}, in)
	}
	return dynamic
}

func (d *document) checkExpression(n *yaml.Node, p part, in place) {
	if len(in.contexts) == 0 {
		d.addInsidef(n, p.offset, domain.WorkflowSeverityError, domain.WorkflowMalformedExpression, "%s can't have expressions", in.name)
		return
	}
	e, err := parseExpression(p.text)
	if err != nil {
		d.addInsidef(n, p.offset, domain.WorkflowSeverityError, domain.WorkflowMalformedExpression, "the expression %s is wrong: %v", short(p.text), err)
		return
	}
	for _, f := range e.functions {
		if !slices.Contains(functionNames, strings.ToLower(f)) {
			d.addInsidef(n, p.offset, domain.WorkflowSeverityError, domain.WorkflowUnsupportedFunction, "the function %s isn't supported", short(f))
		}
	}
	for _, r := range e.references {
		name := strings.ToLower(r[0])
		switch {
		case !slices.Contains(contextNames, name):
			d.addInsidef(n, p.offset, domain.WorkflowSeverityError, domain.WorkflowUnsupportedContext, "the context %s isn't supported", short(r[0]))
		case !slices.Contains(in.contexts, name):
			d.addInsidef(n, p.offset, domain.WorkflowSeverityError, domain.WorkflowUnsupportedContext, "%s can't use the context %s", in.name, short(r[0]))
		case name == "secrets" || name == "vars":
			d.addInsidef(n, p.offset, domain.WorkflowSeverityWarning, domain.WorkflowUnsupportedContext, "%s needs a value that isn't in the repository", short(strings.Join(r, ".")))
		}
	}
}

// part is a piece of a text: an expression without its "${{" and "}}", or what is
// around them.
type part struct {
	text       string
	expression bool
	// offset is where the piece, or its "${{", starts.
	offset int
}

type splitError struct {
	offset int
	why    string
}

func split(s string) ([]part, *splitError) {
	var out []part
	pos := 0
	for {
		open := strings.Index(s[pos:], "${{")
		if open < 0 {
			if pos < len(s) {
				out = append(out, part{text: s[pos:], offset: pos})
			}
			return out, nil
		}
		open += pos
		if open > pos {
			out = append(out, part{text: s[pos:open], offset: pos})
		}
		end, quoted := -1, false
		for i := open + 3; i < len(s); i++ {
			if s[i] == '\'' {
				quoted = !quoted
			}
			if !quoted && strings.HasPrefix(s[i:], "}}") {
				end = i
				break
			}
		}
		if end < 0 {
			return nil, &splitError{open, `an expression has no closing "}}"`}
		}
		out = append(out, part{text: s[open+3 : end], expression: true, offset: open})
		pos = end + 2
	}
}

// expression is what a checked expression uses.
type expression struct {
	// references are the contexts with their properties. "*" stands for a property
	// that isn't fixed.
	references [][]string
	functions  []string
	// plain says that the expression is nothing but its one reference.
	plain bool
}

var expressionToken = regexp.MustCompile(`^(?:\s+|'(?:[^']|'')*'|[A-Za-z_][A-Za-z0-9_-]*|[-+]?0x[0-9A-Fa-f]+|[-+]?0o[0-7]+|[-+]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][-+]?[0-9]+)?|==|!=|<=|>=|&&|\|\||[<>!().,*\[\]])`)

const maxExpressionDepth = 50

type expressionParser struct {
	tokens []string
	depth  int
	out    expression
}

func parseExpression(s string) (expression, error) {
	p := expressionParser{}
	for s != "" {
		t := expressionToken.FindString(s)
		if t == "" {
			return expression{}, fmt.Errorf("unexpected %s", short(s))
		}
		s = s[len(t):]
		if strings.TrimSpace(t) != "" {
			p.tokens = append(p.tokens, t)
		}
	}
	if len(p.tokens) == 0 {
		return expression{}, errors.New("it is empty")
	}
	if err := p.operation(); err != nil {
		return expression{}, err
	}
	if len(p.tokens) > 0 {
		return expression{}, fmt.Errorf("unexpected %s", short(p.tokens[0]))
	}
	return p.out, nil
}

func (p *expressionParser) take(token string) bool {
	if len(p.tokens) > 0 && p.tokens[0] == token {
		p.tokens = p.tokens[1:]
		return true
	}
	return false
}

func (p *expressionParser) expect(token string) error {
	if !p.take(token) {
		return fmt.Errorf("%q is missing", token)
	}
	return nil
}

// operation parses values with operators between them. Their precedence doesn't matter
// for a check.
func (p *expressionParser) operation() error {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > maxExpressionDepth {
		return errors.New("it is nested too deep")
	}
	for operands := 1; ; operands++ {
		plain := true
		for p.take("!") {
			plain = false
		}
		reference, err := p.operand()
		if err != nil {
			return err
		}
		p.out.plain = p.depth == 1 && operands == 1 && plain && reference
		if len(p.tokens) == 0 || !slices.Contains([]string{"==", "!=", "<", ">", "<=", ">=", "&&", "||"}, p.tokens[0]) {
			return nil
		}
		p.tokens = p.tokens[1:]
	}
}

// operand parses one value and reports whether it is only a reference.
func (p *expressionParser) operand() (bool, error) {
	if len(p.tokens) == 0 {
		return false, errors.New("a value is missing at its end")
	}
	t := p.tokens[0]
	p.tokens = p.tokens[1:]
	index := -1
	switch {
	case t == "(":
		if err := p.operation(); err != nil {
			return false, err
		}
		if err := p.expect(")"); err != nil {
			return false, err
		}
	case t[0] == '\'' || t[0] >= '0' && t[0] <= '9' || t[0] == '-' || t[0] == '+' || t[0] == '.' && len(t) > 1:
		return false, nil
	case t[0] == '_' || t[0] >= 'a' && t[0] <= 'z' || t[0] >= 'A' && t[0] <= 'Z':
		if p.take("(") {
			p.out.functions = append(p.out.functions, t)
			if !p.take(")") {
				for {
					if err := p.operation(); err != nil {
						return false, err
					}
					if p.take(")") {
						break
					}
					if err := p.expect(","); err != nil {
						return false, err
					}
				}
			}
			break
		}
		switch strings.ToLower(t) {
		case "true", "false", "null", "nan", "infinity":
			return false, nil
		}
		index = len(p.out.references)
		p.out.references = append(p.out.references, []string{t})
	default:
		return false, fmt.Errorf("unexpected %s", short(t))
	}
	return index >= 0, p.properties(index)
}

// properties parses what follows a value, such as ".a['b'].*". Index is its place in
// the references, or -1.
func (p *expressionParser) properties(index int) error {
	add := func(name string) {
		if index >= 0 {
			p.out.references[index] = append(p.out.references[index], name)
		}
	}
	for {
		switch {
		case p.take("."):
			if len(p.tokens) == 0 {
				return errors.New(`a name is missing after "."`)
			}
			t := p.tokens[0]
			if t != "*" && !identifier.MatchString(t) {
				return fmt.Errorf("unexpected %s after %q", short(t), ".")
			}
			p.tokens = p.tokens[1:]
			add(t)
		case p.take("["):
			name := "*"
			if len(p.tokens) > 1 && p.tokens[0][0] == '\'' && p.tokens[1] == "]" {
				name = strings.ReplaceAll(p.tokens[0][1:len(p.tokens[0])-1], "''", "'")
			}
			if !p.take("*") {
				if err := p.operation(); err != nil {
					return err
				}
			}
			if err := p.expect("]"); err != nil {
				return err
			}
			add(name)
		default:
			return nil
		}
	}
}

var identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)
