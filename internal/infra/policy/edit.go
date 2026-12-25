package policy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/tailscale/hujson"
)

// This file edits the source of a policy document, so that a change keeps the
// keys that Combine does not know and the comments of what it does not touch.

// modeledKeys are the top-level keys that Combine reads. All others belong to
// other services, or to nobody that it knows.
var modeledKeys = []string{"groups", "combine", "bundle_assignments", "tests"}

// element is an array element or object member with the comments that belong to
// it: lead stands above it, and trail follows it on its last line.
type element struct {
	name  hujson.Value // of a member
	value hujson.Value
	lead  hujson.Extra
	trail hujson.Extra
}

// splitTrail splits extra after the comments that start on its first line.
func splitTrail(extra hujson.Extra) (trail, rest hujson.Extra) {
	end := 0
	for i := 0; i < len(extra); {
		switch {
		case extra[i] == '\n':
			return extra[:end], extra[end:]
		case extra[i] != '/':
			i++
		default:
			i += len(commentAt(extra[i:]))
			end = i
			if extra[i-1] == '\n' {
				return extra[:end], extra[end:]
			}
		}
	}
	return extra[:end], extra[end:]
}

// commentAt returns the comment at the start of b, with the newline that ends a
// line comment.
func commentAt(b []byte) []byte {
	end := "\n"
	if bytes.HasPrefix(b, []byte("/*")) {
		end = "*/"
	}
	if i := bytes.Index(b[min(2, len(b)):], []byte(end)); i >= 0 {
		return b[:2+i+len(end)]
	}
	return b
}

// comments returns the comments in extra, without surrounding whitespace.
func comments(extra hujson.Extra) []string {
	var out []string
	for i := 0; i < len(extra); {
		if extra[i] != '/' {
			i++
			continue
		}
		c := commentAt(extra[i:])
		out = append(out, strings.TrimSpace(string(c)))
		i += len(c)
	}
	return out
}

// valueComments returns every comment in v.
func valueComments(v *hujson.Value) []string {
	var out []string
	for w := range v.All() {
		out = append(out, comments(w.BeforeExtra)...)
		out = append(out, comments(w.AfterExtra)...)
		switch c := w.Value.(type) {
		case *hujson.Object:
			out = append(out, comments(c.AfterExtra)...)
		case *hujson.Array:
			out = append(out, comments(c.AfterExtra)...)
		}
	}
	return out
}

func (e *element) comments() []string {
	return slices.Concat(comments(e.lead), valueComments(&e.name), valueComments(&e.value), comments(e.trail))
}

// bare returns e without its comments.
func (e element) bare() element {
	out := element{name: e.name, value: e.value.Clone()}
	if e.name.Value != nil {
		out.name = e.name.Clone()
		out.name.Minimize()
	}
	out.value.Minimize()
	return out
}

// keepComments adds the comments of old that e lost above e.
func (e *element) keepComments(old element) {
	left := e.comments()
	for _, c := range old.comments() {
		if i := slices.Index(left, c); i >= 0 {
			left = slices.Delete(left, i, i+1)
			continue
		}
		e.lead = slices.Concat(e.lead, hujson.Extra("\n"+c+"\n"))
	}
}

// arrayElements splits v, which stays unchanged, or returns nil.
func arrayElements(v hujson.Value) []element {
	arr, ok := v.Clone().Value.(*hujson.Array)
	if !ok {
		return nil
	}
	out := make([]element, len(arr.Elements))
	for i, v := range arr.Elements {
		out[i] = element{value: v, lead: v.BeforeExtra}
		out[i].value.BeforeExtra = nil
	}
	assignTrails(out, arr.AfterExtra)
	return out
}

// objectMembers splits v, which stays unchanged, or returns nil.
func objectMembers(v hujson.Value) []element {
	obj, ok := v.Clone().Value.(*hujson.Object)
	if !ok {
		return nil
	}
	out := make([]element, len(obj.Members))
	for i, m := range obj.Members {
		out[i] = element{name: m.Name, value: m.Value, lead: m.Name.BeforeExtra}
		out[i].name.BeforeExtra = nil
	}
	assignTrails(out, obj.AfterExtra)
	return out
}

// assignTrails moves the comments on the line of each element from what follows
// it to the element. A comment on the line of the opening bracket belongs to no
// element, unless there is no line break at all.
func assignTrails(list []element, after hujson.Extra) {
	for i := range list {
		next := after
		if i+1 < len(list) {
			next = list[i+1].lead
		}
		trail, rest := splitTrail(next)
		list[i].trail = trail
		if i+1 < len(list) {
			list[i+1].lead = rest
		}
	}
	if len(list) > 0 {
		if trail, rest := splitTrail(list[0].lead); len(trail) > 0 && trail[len(trail)-1] == '\n' {
			list[0].lead = rest
		}
	}
}

// extras returns what stands before each element and before the closing bracket.
func extras(list []element) (before []hujson.Extra, after hujson.Extra) {
	var trail hujson.Extra
	for _, e := range list {
		// A comment above e must not end up on the line of what precedes it.
		if own, _ := splitTrail(e.lead); len(own) > 0 && !bytes.HasSuffix(trail, []byte("\n")) {
			trail = append(slices.Clone(trail), '\n')
		}
		before = append(before, slices.Concat(trail, e.lead))
		trail = e.trail
	}
	return before, trail
}

func joinArray(list []element) hujson.Value {
	arr := &hujson.Array{}
	before, after := extras(list)
	for i, e := range list {
		e.value.BeforeExtra = before[i]
		arr.Elements = append(arr.Elements, e.value)
	}
	arr.AfterExtra = after
	return hujson.Value{Value: arr}
}

func joinObject(list []element) hujson.Value {
	obj := &hujson.Object{}
	before, after := extras(list)
	for i, e := range list {
		e.name.BeforeExtra = before[i]
		obj.Members = append(obj.Members, hujson.ObjectMember{Name: e.name, Value: e.value})
	}
	obj.AfterExtra = after
	return hujson.Value{Value: obj}
}

func (e *element) key() string {
	if name, ok := e.name.Value.(hujson.Literal); ok {
		return name.String()
	}
	return ""
}

func newMember(key string, value hujson.Value) element {
	return element{name: hujson.Value{Value: hujson.String(key)}, value: value}
}

// toValue returns the JSON of v.
func toValue(v any) (hujson.Value, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return hujson.Value{}, fmt.Errorf("encode policy: %w", err)
	}
	out, err := hujson.Parse(buf.Bytes())
	out.BeforeExtra, out.AfterExtra = nil, nil
	return out, err
}

// plain returns the standard, minimal JSON of v, to compare values.
func plain(v hujson.Value) string {
	v = v.Clone()
	v.Minimize()
	return v.String()
}

// updateArray returns want with the elements that old has too, comments included.
func updateArray(old, want hujson.Value) hujson.Value {
	have := arrayElements(old)
	list := arrayElements(want)
	for i := range list {
		value := plain(list[i].value)
		if j := slices.IndexFunc(have, func(e element) bool { return plain(e.value) == value }); j >= 0 {
			list[i] = have[j]
			have = slices.Delete(have, j, j+1)
		}
	}
	return joinArray(list)
}

// updateObject returns want, an object without comments, as an edit of old.
func updateObject(old, want hujson.Value) hujson.Value {
	wanted := objectMembers(want)
	var list []element
	for _, e := range objectMembers(old) {
		i := slices.IndexFunc(wanted, func(w element) bool { return strings.EqualFold(w.key(), e.key()) })
		if i < 0 {
			continue
		}
		w := wanted[i]
		wanted = slices.Delete(wanted, i, i+1)
		if plain(e.value) != plain(w.value) {
			if w.value.Value.Kind() == '[' {
				e.value.Value = updateArray(e.value, w.value).Value
			} else {
				e.value.Value = w.value.Value
			}
		}
		list = append(list, e)
	}
	return joinObject(append(list, wanted...))
}

// rootMembers parses source. An empty one counts as an empty object.
func rootMembers(source []byte) (members []element, total int, err error) {
	if len(bytes.TrimSpace(source)) == 0 {
		return nil, 0, nil
	}
	root, err := hujson.Parse(source)
	if err != nil {
		return nil, 0, err
	}
	if root.Value.Kind() != '{' {
		return nil, 0, errors.New("the policy document is not an object")
	}
	return objectMembers(root), len(valueComments(&root)), nil
}

// otherKeys returns the top-level values in the source of p that Combine does not
// know, by key and without comments. A repeated key has several.
func (p *Policy) otherKeys() (map[string][]string, error) {
	out := map[string][]string{}
	if len(p.source) == 0 {
		return out, nil
	}
	members, _, err := rootMembers(p.source)
	if err != nil {
		return nil, err
	}
	for _, e := range members {
		if key := e.key(); !slices.Contains(modeledKeys, key) {
			out[key] = append(out[key], plain(e.value))
		}
	}
	return out, nil
}

// Update returns the source of p with the groups, rules, bundle assignments and
// tests of next. It keeps all other keys, and the comments of those, of groups
// and of rules with an ID. dropped counts the comments that it cannot keep.
func (p *Policy) Update(next *Policy) (source []byte, dropped uint32, err error) {
	members, total, err := rootMembers(p.source)
	if err != nil {
		// It cannot be in force either, so there is nothing to keep.
		members, total = nil, 0
	}
	// A key that is there twice counts as its last value.
	last := map[string]int{}
	for i := range members {
		last[members[i].key()] = i
	}
	section := func(key string) hujson.Value {
		if i, ok := last[key]; ok {
			return members[i].value
		}
		return hujson.Value{Value: hujson.Literal("null")}
	}

	values := map[string]hujson.Value{}
	if values["groups"], err = updateGroups(section("groups"), next.Groups); err != nil {
		return nil, 0, err
	}
	if values["combine"], err = p.updateRules(section("combine"), next.Combine); err != nil {
		return nil, 0, err
	}
	if len(next.BundleAssignments) > 0 {
		if values["bundle_assignments"], err = toValue(next.BundleAssignments); err != nil {
			return nil, 0, err
		}
	}
	if len(next.Tests) > 0 {
		if values["tests"], err = toValue(next.Tests); err != nil {
			return nil, 0, err
		}
	}

	var list []element
	for i, e := range members {
		key := e.key()
		if !slices.Contains(modeledKeys, key) {
			list = append(list, e)
			continue
		}
		if v, ok := values[key]; ok && last[key] == i {
			list = append(list, newMember(key, v))
			delete(values, key)
		}
	}
	for _, key := range modeledKeys {
		if v, ok := values[key]; ok {
			list = append(list, newMember(key, v))
		}
	}
	root := joinObject(list)
	left := len(valueComments(&root))
	root.Format()
	source = root.Pack()

	// Whatever happened to the source, it must say exactly what was asked for.
	got, _, err := parse(source)
	if err != nil {
		return nil, 0, fmt.Errorf("edit policy: %w", err)
	}
	if err := sameDocument(got, next); err != nil {
		return nil, 0, err
	}
	return source, uint32(max(total-left, 0)), nil //nolint:gosec // bounded by the size of the document
}

// sameDocument returns an error unless a and b give the same grants.
func sameDocument(a, b *Policy) error {
	shared := func(p *Policy) (string, error) {
		doc := p.Clone()
		for i := range doc.Combine {
			r := &doc.Combine[i]
			var grants []Grant
			for _, g := range r.sharedGrants() {
				grants = append(grants, Grant{Permission: g.GetPermission(), Scope: g.GetScope()})
			}
			r.Repo, r.Capabilities, r.Branches, r.Grants = "", nil, nil, grants
		}
		for name, members := range doc.Groups {
			if members == nil {
				doc.Groups[name] = []string{}
			}
		}
		data, err := doc.Canonical()
		return string(data), err
	}
	x, err := shared(a)
	if err != nil {
		return err
	}
	y, err := shared(b)
	if err != nil {
		return err
	}
	if x != y {
		return errors.New("edit policy: the edited document does not match the change")
	}
	return nil
}

func updateGroups(old hujson.Value, groups map[string][]string) (hujson.Value, error) {
	members := objectMembers(old)
	last := map[string]int{}
	for i := range members {
		last[members[i].key()] = i
	}
	var list []element
	write := func(name string, before *element) error {
		value, err := toValue(append([]string{}, groups[name]...))
		if err != nil {
			return err
		}
		if before == nil {
			list = append(list, newMember(name, value))
			return nil
		}
		e := *before
		if plain(e.value) != plain(value) {
			e.value.Value = updateArray(e.value, value).Value
			e.keepComments(*before)
		}
		list = append(list, e)
		return nil
	}
	for i := range members {
		name := members[i].key()
		if _, ok := groups[name]; !ok || last[name] != i {
			continue
		}
		if err := write(name, &members[i]); err != nil {
			return hujson.Value{}, err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(groups)) {
		if _, had := last[name]; had {
			continue
		}
		if err := write(name, nil); err != nil {
			return hujson.Value{}, err
		}
	}
	return joinObject(list), nil
}

// updateRules returns rules as an edit of old, the source of the rules of p.
func (p *Policy) updateRules(old hujson.Value, rules []Rule) (hujson.Value, error) {
	elements := arrayElements(old)
	if len(elements) != len(p.Combine) {
		elements = nil // the source of p is not valid
	}
	list := make([]element, 0, len(rules))
	for i := range rules {
		value, err := toValue(rules[i].clone())
		if err != nil {
			return hujson.Value{}, err
		}
		id := rules[i].ID
		j := slices.IndexFunc(p.Combine, func(r Rule) bool { return id != "" && r.ID == id })
		if j < 0 || elements == nil {
			list = append(list, element{value: value})
			continue
		}
		e := elements[j]
		// Compare what was parsed: the source may write the same differently.
		was, err := toValue(p.Combine[j].clone())
		if err != nil {
			return hujson.Value{}, err
		}
		if plain(was) != plain(value) {
			e.value.Value = updateObject(e.value, value).Value
			e.keepComments(elements[j])
		}
		list = append(list, e)
	}
	return joinArray(list), nil
}

// RestoreSource returns the document old, an earlier revision, to replace p with.
// Keys that Combine does not know stay as they are in p: they are not Combine's
// to roll back.
func (p *Policy) RestoreSource(old string) []byte {
	was, _, err := rootMembers([]byte(old))
	if err != nil {
		return []byte(old) // validation reports it
	}
	current, _, err := rootMembers(p.source)
	if err != nil {
		return []byte(old) // nothing readable to keep
	}
	foreign := func(e element) bool { return !slices.Contains(modeledKeys, e.key()) }
	text := func(list []element) string {
		var kept []element
		for _, e := range list {
			if foreign(e) {
				kept = append(kept, e.bare())
			}
		}
		v := joinObject(kept)
		return v.String()
	}
	if text(was) == text(current) {
		return []byte(old)
	}
	list := slices.DeleteFunc(was, foreign)
	for _, e := range current {
		if foreign(e) {
			list = append(list, e)
		}
	}
	root := joinObject(list)
	root.Format()
	return root.Pack()
}
