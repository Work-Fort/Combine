package domain

import (
	"errors"
	"testing"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
)

func TestMergeCeilingNumbers(t *testing.T) {
	want := map[MergeCeiling]commonv1.MergePolicy{
		MergeCeilingUnset:    commonv1.MergePolicy_MERGE_POLICY_UNSPECIFIED,
		MergeCeilingLead:     commonv1.MergePolicy_MERGE_POLICY_LEAD_APPROVES,
		MergeCeilingHuman:    commonv1.MergePolicy_MERGE_POLICY_HUMAN_ONLY,
		MergeCeilingUpstream: commonv1.MergePolicy_MERGE_POLICY_UPSTREAM_ONLY,
	}
	for c, p := range want {
		if int32(c) != int32(p) {
			t.Errorf("ceiling %d is %s in Proto", c, p)
		}
	}
	for n := range commonv1.MergePolicy_name {
		if _, ok := want[MergeCeiling(n)]; !ok {
			t.Errorf("Proto has a policy %d that Combine doesn't know", n)
		}
	}
}

func TestMergeCeilingCheck(t *testing.T) {
	const merge, push, publish = BranchMerge, BranchPush, BranchPublish
	type call struct {
		change       BranchChange
		person, main bool
		lead         error
	}
	// What each ceiling allows; everything else is refused.
	all := []call{}
	for _, ch := range []BranchChange{merge, push, publish} {
		for _, person := range []bool{true, false} {
			for _, main := range []bool{true, false} {
				for _, lead := range []error{nil, ErrNotProjectLead, ErrProjectLeadsUnavailable} {
					all = append(all, call{ch, person, main, lead})
				}
			}
		}
	}
	feature := func(c call) bool { return c.change == push && !c.main }
	for c, allowed := range map[MergeCeiling]func(call) bool{
		MergeCeilingUnset:    func(call) bool { return true },
		MergeCeilingLead:     func(c call) bool { return c.person || !c.main || c.lead == nil },
		MergeCeilingHuman:    func(c call) bool { return c.person || !c.main },
		MergeCeilingUpstream: func(c call) bool { return feature(c) },
		4:                    func(c call) bool { return feature(c) },
		-1:                   func(c call) bool { return feature(c) },
	} {
		for _, in := range all {
			err := c.Check(in.change, in.person, func() bool { return in.main }, func() error { return in.lead })
			if (err == nil) != allowed(in) || err != nil && errors.Is(err, ErrMergeCeiling) == (c == MergeCeilingLead && in.lead == ErrProjectLeadsUnavailable) {
				t.Errorf("ceiling %d, %+v = %v", c, in, err)
			}
		}
	}
}
