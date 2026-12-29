package storetest

import (
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

// LFSUsage tests the sizes of the LFS objects of the repositories of s, which must
// not hold any named lfsusage-*.
func LFSUsage(t *testing.T, s domain.Store) {
	t.Helper()
	ctx := t.Context()
	ids := make(map[string]int64)
	for _, name := range []string{"lfsusage-none", "lfsusage-one", "lfsusage-two"} {
		if err := s.CreateRepo(ctx, &domain.Repo{Name: name}); err != nil {
			t.Fatal(err)
		}
		r, err := s.GetRepoByName(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = r.ID
	}
	const big = 5 << 40
	for _, o := range []struct {
		repo, oid string
		size      int64
	}{{"lfsusage-one", "a", 7}, {"lfsusage-two", "a", 7}, {"lfsusage-two", "b", big}} {
		if err := s.CreateLFSObject(ctx, ids[o.repo], o.oid, o.size); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.LFSUsage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got[ids["lfsusage-none"]]; ok || got[ids["lfsusage-one"]] != 7 || got[ids["lfsusage-two"]] != big+7 {
		t.Errorf("LFS usage = %v of %v", got, ids)
	}
}
