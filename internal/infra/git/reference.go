package git

import "strings"

const (
	// HEAD represents the name of the HEAD reference.
	HEAD = "HEAD"
	// RefsHeads represents the prefix for branch references.
	RefsHeads = "refs/heads/"
	// RefsTags represents the prefix for tag references.
	RefsTags = "refs/tags/"
)

// Reference is a ref and the object it points to.
type Reference struct {
	ID      string
	Refspec string
}

// ReferenceName is a Refspec wrapper.
type ReferenceName string

// String returns the reference name i.e. refs/heads/master.
func (r ReferenceName) String() string {
	return string(r)
}

// Short returns the short name of the reference i.e. master.
func (r ReferenceName) Short() string {
	if short, ok := strings.CutPrefix(string(r), RefsHeads); ok {
		return short
	}
	return strings.TrimPrefix(string(r), RefsTags)
}

// Name returns the reference name i.e. refs/heads/master.
func (r *Reference) Name() ReferenceName {
	return ReferenceName(r.Refspec)
}

// IsBranch returns true if the reference is a branch.
func (r *Reference) IsBranch() bool {
	return strings.HasPrefix(r.Refspec, RefsHeads)
}

// IsTag returns true if the reference is a tag.
func (r *Reference) IsTag() bool {
	return strings.HasPrefix(r.Refspec, RefsTags)
}
