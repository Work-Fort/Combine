package web

import (
	"maps"
	"strings"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/forge/forgetest"
)

func TestForgeAnswersStayPlain(t *testing.T) {
	now := time.Date(2026, 12, 24, 10, 0, 0, 123456789, time.UTC)
	settings := forgetest.FixtureSettings()
	zero, no, empty, none := 0, false, "", []string{}
	noActors := []domain.ForgeBypassActor{}
	// Known but empty fields, next to unknown ones.
	rules := []domain.ForgeBranchRule{
		{Name: "none", Targets: none},
		{
			Name: "empty", Targets: none, RequirePullRequest: &no, RequiredApprovals: &zero, RequiredStatusChecks: &none, BlockForcePush: &no,
			BlockDeletion: &no, LinearHistory: &no, BypassActors: &noActors,
		},
		filled[domain.ForgeBranchRule](),
	}
	desired := func(s domain.ForgeDesiredSettings) *backend.ForgeDesired {
		return &backend.ForgeDesired{Repo: "app", Revision: 1 << 60, Settings: s, CreatedAt: now}
	}
	diff := domain.DiffForge(domain.ForgeDesiredSettings{Settings: &settings, BranchRules: rules},
		domain.ForgeState{Settings: domain.ForgeRepoSettings{Description: &empty, Topics: &none}, BranchRules: forgetest.FixtureRules()})
	for _, tc := range []struct {
		before any
		answer proto.Message
	}{
		{&domain.ForgeState{BranchRules: []domain.ForgeBranchRule{}, Unknown: []string{"branch_rules"}, FetchedAt: now}, &combinev1.ForgeState{}},
		{&domain.ForgeState{Forge: "github", Settings: settings, BranchRules: append(forgetest.FixtureRules(), rules...), FetchedAt: now}, &combinev1.ForgeState{}},
		{&domain.ForgeState{
			Settings:    domain.ForgeRepoSettings{DefaultBranch: &empty, Description: &empty, Homepage: &empty, Topics: &none, DeleteBranchOnMerge: &no},
			BranchRules: rules, FetchedAt: now,
		}, &combinev1.ForgeState{}},
		{filled[*domain.ForgeState](), &combinev1.ForgeState{}},
		{desired(domain.ForgeDesiredSettings{}), &combinev1.ForgeDesired{}},
		{desired(domain.ForgeDesiredSettings{Settings: &domain.ForgeRepoSettings{}, BranchRules: []domain.ForgeBranchRule{}}), &combinev1.ForgeDesired{}},
		{desired(domain.ForgeDesiredSettings{Settings: &settings, BranchRules: rules}), &combinev1.ForgeDesired{}},
		{filled[*backend.ForgeDesired](), &combinev1.ForgeDesired{}},
		{map[string]any{"revisions": []*backend.ForgeDesired{}}, &combinev1.ListForgeDesiredResponse{}},
		{map[string]any{"revisions": []*backend.ForgeDesired{desired(domain.ForgeDesiredSettings{}), filled[*backend.ForgeDesired]()}}, &combinev1.ListForgeDesiredResponse{}},
		{&backend.ForgeDiffResult{ForgeDiff: &domain.ForgeDiff{Entries: []domain.ForgeDiffEntry{}}}, &combinev1.ForgeDiff{}},
		{&backend.ForgeDiffResult{
			Repo: "app", DesiredRevision: 3, CheckedAt: now, Forge: "github", Upstream: "u", ForgeDiff: diff, LastReport: &backend.ForgeDriftReport{CheckedAt: now},
		}, &combinev1.ForgeDiff{}},
		{&backend.ForgeDiffResult{ForgeDiff: diff, LastReport: filled[*backend.ForgeDriftReport]()}, &combinev1.ForgeDiff{}},
	} {
		if err := forgeToProto(tc.before, tc.answer); err != nil {
			t.Fatal(err)
		}
		samePlain(t, tc.before, tc.answer)
	}
}

func TestCIAnswersStayPlain(t *testing.T) {
	samePlainFor(t, same, ciRerunToProto, &backend.ForgeRerunResult{})
	samePlainFor(t, same, ciCancelToProto, &backend.ForgeCancelResult{})
	samePlainFor(t, same, ciDispatchToProto, &backend.ForgeDispatchResult{})
	samePlain(t, map[string]any{"error": "e", "reruns": 0, "max_reruns": 2}, &combinev1.CiRerunLimitError{Error: "e", MaxReruns: 2})
}

func TestReadDispatchBody(t *testing.T) {
	for body, want := range map[string]map[string]string{
		"": nil, " \n": nil, "{}": nil, "null": nil, `{"ref":"x","inputs":null}`: nil, `{"inputs":{}}`: nil,
		`{"inputs":{"v":1.10,"id":9007199254740993,"e":1e3,"s":"a","b":false}}`: {"v": "1.10", "id": "9007199254740993", "e": "1e3", "s": "a", "b": "false"},
	} {
		got, err := readDispatchBody(strings.NewReader(body), &combinev1.DispatchCiWorkflowRequest{})
		if err != nil || !maps.Equal(got, want) {
			t.Errorf("%s = %v (%v), want %v", body, got, err, want)
		}
	}
	for _, body := range []string{`{"Inputs":{}}`, `{"refs":"x"}`, `{"inputs":[]}`, `{"ref":1}`, `{"inputs":{"a":null}}`, `[]`, `{`} {
		if _, err := readDispatchBody(strings.NewReader(body), &combinev1.DispatchCiWorkflowRequest{}); err == nil {
			t.Errorf("%s was accepted", body)
		}
	}
}
