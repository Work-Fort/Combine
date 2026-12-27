package hive

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Combine/internal/domain"
)

// leadTeam has the Leads of its projects as members.
func leadTeam(slug string, projects ...*hivev1.DirectoryProject) *hivev1.DirectoryTeam {
	team := &hivev1.DirectoryTeam{Id: "id-" + slug, Slug: slug, Projects: projects}
	for _, p := range projects {
		for _, id := range p.GetLeadAgentIds() {
			team.Members = append(team.Members, &hivev1.DirectoryTeamMember{Kind: domain.PrincipalAgent, Principal: id, Username: id})
		}
	}
	return team
}

func ledBy(id string, agents ...string) *hivev1.DirectoryProject {
	return &hivev1.DirectoryProject{Id: id, Name: id, LeadAgentIds: agents}
}

func agentID(id string) domain.Principal {
	return domain.Principal{Kind: domain.PrincipalAgent, ID: id}
}

// leadHive is a Hive whose answers can change between the checks.
type leadHive struct {
	t       *testing.T
	etag    string
	body    string
	respond http.HandlerFunc
	asked   int
	match   string
	*Syncer
	st    domain.Store
	leads *Leads
}

func newLeadHive(t *testing.T) *leadHive {
	h := &leadHive{t: t}
	var cfg Config
	h.Syncer, h.st, cfg = newHive(t, func(w http.ResponseWriter, r *http.Request) {
		h.asked++
		h.match = r.Header.Get("If-None-Match")
		if h.respond != nil {
			h.respond(w, r)
			return
		}
		w.Header().Set("ETag", `"`+h.etag+`"`)
		if h.match == `"`+h.etag+`"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = io.WriteString(w, h.body)
	})
	h.leads = NewLeads(cfg, h.st)
	return h
}

func (h *leadHive) serve(etag string, teams ...*hivev1.DirectoryTeam) {
	h.etag, h.respond = etag, nil
	h.body = marshal(h.t, &hivev1.TeamDirectory{Etag: etag, TeamCount: proto.Int32(int32(len(teams))), Teams: teams})
}

func (h *leadHive) sync() {
	h.t.Helper()
	if err := h.Sync(h.t.Context()); err != nil {
		h.t.Fatal(err)
	}
}

func (h *leadHive) want(when, agent, project string, want error) {
	h.t.Helper()
	before := h.asked
	if err := domain.CheckProjectLead(h.t.Context(), h.leads, agentID(agent), project); !errors.Is(err, want) {
		h.t.Errorf("%s: %s leads %s: %v, want %v", when, agent, project, err, want)
	}
	if h.asked != before+1 {
		h.t.Errorf("%s: asked Hive %d times, want once", when, h.asked-before)
	}
}

// Hive's agent records have the names of projects, not their IDs, and the project that an
// agent works on now says nothing about whose Lead it is. So only the directory is asked.
func TestLeadThatWorksOnAnotherProject(t *testing.T) {
	h := newLeadHive(t)
	other := ledBy("prj_2")
	other.EligibleHolderAgentIds = []string{"lead", "worker"}
	team := leadTeam("a", ledBy("prj_1", "lead"), other)
	team.Members = append(team.Members, &hivev1.DirectoryTeamMember{Kind: domain.PrincipalAgent, Principal: "worker", Username: "worker"})
	h.serve("e1", team)
	check := func(who, project string) error {
		return domain.CheckTeamProjectLead(t.Context(), h.leads, agentID(who), "id-a", project)
	}
	if err := check("lead", "prj_1"); err != nil {
		t.Errorf("Lead of prj_1: %v", err)
	}
	for _, c := range [][2]string{{"lead", "prj_2"}, {"worker", "prj_1"}, {"worker", "prj_2"}} {
		if err := check(c[0], c[1]); !errors.Is(err, domain.ErrNotProjectLead) {
			t.Errorf("%s of %s: %v", c[0], c[1], err)
		}
	}
}

func TestCurrentProjectLeads(t *testing.T) {
	h := newLeadHive(t)
	notLead, unavailable := domain.ErrNotProjectLead, domain.ErrProjectLeadsUnavailable

	h.serve("e1", leadTeam("a", ledBy("prj_1", "lead"), ledBy("prj_2", "sibling")))
	h.want("before any sync", "lead", "prj_1", nil)
	if h.match != "" {
		t.Errorf("If-None-Match %s without a stored copy", h.match)
	}
	h.sync()
	h.want("confirmed", "lead", "prj_1", nil)
	if h.match != `"e1"` {
		t.Errorf("If-None-Match = %s", h.match)
	}
	h.want("sibling project", "sibling", "prj_1", notLead)
	h.want("unknown project", "lead", "prj_9", notLead)

	// The stored copy still has the Lead, but only Hive's answer counts.
	h.serve("e2", leadTeam("a", ledBy("prj_1"), ledBy("prj_2", "sibling")))
	h.want("removed", "lead", "prj_1", notLead)
	h.serve("e3", leadTeam("a"), leadTeam("b", ledBy("prj_1", "new-lead")))
	h.want("moved to another team", "lead", "prj_1", notLead)
	h.want("moved to another team", "new-lead", "prj_1", nil)
	h.serve("e4", leadTeam("a", ledBy("prj_1", "lead")), leadTeam("b", ledBy("prj_1", "lead")))
	h.want("in two teams", "lead", "prj_1", notLead)
	h.serve("e5", leadTeam("a", ledBy("prj_1", "lead"), ledBy("prj_1", "other")))
	h.want("listed twice in a team", "lead", "prj_1", notLead)

	outside := leadTeam("a", ledBy("prj_1", "lead"))
	outside.Members = nil
	h.serve("e5b", outside, leadTeam("b", ledBy("prj_2", "lead")))
	h.want("listed, but only in another team", "lead", "prj_1", notLead)

	// An older Hive.
	h.etag, h.body = "e6", `{"etag":"e6","teams":[{"id":"t","slug":"a","members":[{"kind":"agent","principal":"lead","username":"lead","is_lead":true}],"projects":[{"id":"prj_1","name":"p"}]}]}`
	h.want("without lead_agent_ids", "lead", "prj_1", notLead)

	// The stored copy says yes in all of these.
	for name, respond := range map[string]http.HandlerFunc{
		"304 for another ETag": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("ETag", `"e0"`)
			w.WriteHeader(http.StatusNotModified)
		},
		"error":     func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) },
		"forbidden": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) },
		"redirect":  func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/elsewhere", http.StatusFound) },
		"malformed": func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"etag":"e1"}`) },
	} {
		h.respond = respond
		h.want(name, "lead", "prj_1", unavailable)
	}
	h.respond = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotModified) }
	h.want("304 without an ETag", "lead", "prj_1", nil) // there is only one it can mean

	// Without a usable copy there is nothing that a 304 could confirm.
	if err := h.st.ReplaceTeamDirectory(t.Context(), "e1", []domain.Team{{ID: "t", Slug: "a", Projects: []domain.TeamProject{{ID: "prj_1"}}}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	h.want("304 to a copy from before Leads", "lead", "prj_1", unavailable)
	h.serve("e1", leadTeam("a", ledBy("prj_1", "lead")))
	h.want("copy from before Leads", "lead", "prj_1", nil)
	h.sync()
	d, err := h.st.GetTeamDirectory(t.Context())
	if err != nil || !reflect.DeepEqual(d.Teams[0].Projects[0].LeadAgentIDs, []string{"lead"}) {
		t.Errorf("the sync kept a copy from before Leads: %+v, %v", d, err)
	}

	asked := h.asked
	for _, who := range []domain.Principal{{}, {Kind: domain.PrincipalUser, ID: "lead"}, agentID("")} {
		if err := domain.CheckProjectLead(t.Context(), h.leads, who, "prj_1"); !errors.Is(err, notLead) {
			t.Errorf("%+v is a Lead: %v", who, err)
		}
	}
	if err := domain.CheckProjectLead(t.Context(), h.leads, agentID("lead"), ""); !errors.Is(err, notLead) {
		t.Errorf("Lead of no project: %v", err)
	}
	if err := domain.CheckProjectLead(t.Context(), nil, agentID("lead"), "prj_1"); !errors.Is(err, notLead) {
		t.Errorf("Lead without a Hive: %v", err)
	}
	if h.asked != asked {
		t.Error("asked Hive about somebody who can't be a Lead")
	}
	if err := domain.CheckProjectLead(t.Context(), NewLeads(Config{URL: "http://x"}, h.st), agentID("lead"), "prj_1"); !errors.Is(err, unavailable) {
		t.Errorf("with an invalid configuration: %v", err)
	}
}

// Combine's part of the lead-* vectors: who is a Lead when a queued write runs,
// and what becomes of the write.
func TestLeadContractVectors(t *testing.T) {
	dir, err := exec.CommandContext(t.Context(), "go", "list", "-m", "-f", "{{.Dir}}", "github.com/Work-Fort/Proto").Output()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "contract-tests", "project_provisioning.json"))
	if err != nil {
		t.Fatal(err)
	}
	type step struct {
		Kind, Caller, Route string
		Request             struct {
			Context struct {
				ActorSubject string `json:"actor_subject"`
			} `json:"context"`
		} `json:"request"`
		Expect struct {
			HTTPStatus int             `json:"http_status"`
			Response   json.RawMessage `json:"response"`
		} `json:"expect"`
	}
	var file struct {
		Vectors []struct {
			ID    string
			Steps []step
		}
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		State commonv1.ProvisioningStepState
		Code  commonv1.ProvisioningErrorCode
	}
	queued := func(err error) outcome {
		switch domain.QueuedLeadFailure(err) {
		case domain.QueuedFailureUnavailable:
			return outcome{commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_FAILED_RETRYABLE, commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE}
		case domain.QueuedFailureConsentMissing:
			return outcome{commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_FAILED_PERMANENT, commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_CONSENT_MISSING}
		}
		return outcome{}
	}
	// What the events do to the directory; the vectors only describe it.
	events := map[string]func(*leadHive){
		"lead-ends-with-project-move": func(h *leadHive) { h.serve("dir-3", leadTeam("team-a"), leadTeam("team-b", ledBy("prj_1"))) },
		"lead-ends-with-team-membership": func(h *leadHive) {
			h.serve("dir-3", leadTeam("team-a", ledBy("prj_1")))
		},
		"lead-ends-when-disabled": func(h *leadHive) { h.serve("dir-3", leadTeam("team-a", ledBy("prj_1"))) },
		"lead-directory-unavailable": func(h *leadHive) {
			h.respond = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }
		},
		"lead-removed-changes-etag":      nil,
		"lead-of-sibling-project-denied": nil,
	}
	ran := 0
	for _, v := range file.Vectors {
		change, ok := events[v.ID]
		if !ok {
			continue
		}
		ran++
		t.Run(v.ID, func(t *testing.T) {
			h := newLeadHive(t)
			h.serve("dir-2", leadTeam("team-a", ledBy("prj_1", "orbit-lead")))
			h.sync()
			checked := false
			for _, s := range v.Steps {
				check := func() error {
					return domain.CheckProjectLead(t.Context(), h.leads, agentID(s.Request.Context.ActorSubject), "prj_1")
				}
				switch {
				case s.Kind == "event":
					change(h)
				case strings.HasSuffix(s.Route, "/v1/directory/teams"):
					var d hivev1.TeamDirectory
					if err := wire.Unmarshal(s.Expect.Response, &d); err != nil {
						t.Fatal(err)
					}
					h.serve(d.GetEtag(), d.GetTeams()...)
					if d.GetEtag() == "dir-2" {
						h.sync()
					}
				case strings.HasSuffix(s.Route, "/workflow-actions/publish-branch"):
					if err := check(); err != nil {
						t.Errorf("when queued: %v", err)
					}
				case strings.HasSuffix(s.Route, "/workflow-actions/merge"):
					checked = true
					if err := check(); !errors.Is(err, domain.ErrNotProjectLead) || s.Expect.HTTPStatus != http.StatusForbidden {
						t.Errorf("merge: %v, want status %d", err, s.Expect.HTTPStatus)
					}
				case strings.HasSuffix(s.Route, "/status"):
					checked = true
					var want struct {
						Operation struct {
							State string
							Error struct{ Code string }
						}
					}
					if err := json.Unmarshal(s.Expect.Response, &want); err != nil {
						t.Fatal(err)
					}
					if got := queued(check()); got.State.String() != want.Operation.State || got.Code.String() != want.Operation.Error.Code {
						t.Errorf("queued write: %v, want %+v", got, want.Operation)
					}
				}
			}
			if !checked {
				t.Error("the vector checked nothing")
			}
		})
	}
	if ran != len(events) {
		t.Errorf("ran %d vectors, want %d", ran, len(events))
	}
}
