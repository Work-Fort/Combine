package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/tests/testports"

	"charm.land/log/v2"
)

type commandsAPI struct {
	*browseAPI
	store domain.Store
}

// newCommandsAPI sets up repositories: ops reads all of org/ but secret/ not;
// bot reads repositories, but no pull requests; boss has nothing.
func newCommandsAPI(t *testing.T, repos ...string) *commandsAPI {
	t.Helper()
	st := openTestStore(t)
	a := &commandsAPI{browseAPI: &browseAPI{t: t}, store: st}
	a.router = newPolicyRouter(t, st, policy.Bootstrap{Admins: []string{"root"}},
		backend.BackendConfig{Ports: testports.Repos(t.TempDir())}, log.New(&strings.Builder{}))
	a.expect(200, "root", "PUT", "/policy", `{"combine": [
		{"repo": "*", "principals": ["kazw"], "capabilities": ["repo:read", "pr:read"]},
		{"repo": "org/*", "principals": ["ops"], "capabilities": ["repo:read", "pr:read"]},
		{"repo": "org/*", "principals": ["bot"], "capabilities": ["repo:read"]},
	]}`, "")
	if _, err := st.UpsertIdentity(t.Context(), "writer", "writer", "", "user"); err != nil {
		t.Fatal(err)
	}
	for _, name := range repos {
		if err := st.CreateRepo(t.Context(), &domain.Repo{Name: name, Description: "About " + name, Private: strings.HasPrefix(name, "secret")}); err != nil {
			t.Fatal(err)
		}
	}
	return a
}

// pull creates a pull request with a status and returns its number.
func (a *commandsAPI) pull(repo, title string, status domain.PullRequestStatus) int64 {
	a.t.Helper()
	r, err := a.store.GetRepoByName(a.t.Context(), repo)
	if err != nil {
		a.t.Fatal(err)
	}
	pr := &domain.PullRequest{RepoID: r.ID, AuthorID: "writer", Title: title, SourceBranch: "feat/x", TargetBranch: "main", Status: domain.PullRequestStatusOpen}
	if err := a.store.CreatePullRequest(a.t.Context(), pr); err != nil {
		a.t.Fatal(err)
	}
	if status != pr.Status {
		pr.Status = status
		if err := a.store.UpdatePullRequest(a.t.Context(), pr); err != nil {
			a.t.Fatal(err)
		}
	}
	return pr.Number
}

func completionsPath(kind, q string, limit int) string {
	return fmt.Sprintf("/commands/%s/completions?q=%s&limit=%d", kind, url.QueryEscape(q), limit)
}

func (a *commandsAPI) complete(user, kind, q string, limit int) []*commonv1.SlashCommandCompletion {
	a.t.Helper()
	var resp commonv1.SlashCommandCompletionsResponse
	if err := wire.Unmarshal([]byte(a.expect(200, user, "GET", completionsPath(kind, q, limit), "", "")), &resp); err != nil {
		a.t.Fatal(err)
	}
	return resp.GetItems()
}

func (a *commandsAPI) wantIDs(user, kind, q string, limit int, want ...string) {
	a.t.Helper()
	var got []string
	for _, item := range a.complete(user, kind, q, limit) {
		got = append(got, item.GetId())
	}
	if !slices.Equal(got, want) {
		a.t.Errorf("%s: %s %q (limit %d) = %q, want %q", user, kind, q, limit, got, want)
	}
}

func TestCommandManifest(t *testing.T) {
	a := newCommandsAPI(t)
	var m commonv1.SlashCommandManifest
	if err := wire.Unmarshal([]byte(a.expect(200, "ops", "GET", "/commands", "", "")), &m); err != nil {
		t.Fatal(err)
	}
	if m.GetVersion() != 1 || len(m.GetCommands()) != 2 {
		t.Fatalf("manifest = %v, want version 1 with 2 commands", &m)
	}
	for i, want := range []struct{ name, description, usage, placeholder, endpoint, route string }{
		{"repo", "Open a repository", "/repo repo", "repo", "/api/v1/commands/repos/completions", "/repos/{arg}"},
		{"pr", "Open a pull request", "/pr repo#number", "repo#number", "/api/v1/commands/pulls/completions", "/?q={arg}"},
	} {
		c := m.GetCommands()[i]
		if c.GetName() != want.name || !c.GetRequiresArg() {
			t.Errorf("command %d = %v, want %+v", i, c, want)
		}
		// The menu shows the app next to them, and the placeholder as it is.
		if c.GetDescription() != want.description || c.GetUsage() != want.usage || c.GetArgPlaceholder() != want.placeholder {
			t.Errorf("/%s texts = %q, %q, %q, want %q, %q, %q", want.name,
				c.GetDescription(), c.GetUsage(), c.GetArgPlaceholder(), want.description, want.usage, want.placeholder)
		}
		if c.GetAction().GetKind() != "navigate" || c.GetAction().GetRoute() != want.route {
			t.Errorf("/%s action = %v, want navigate to %s", want.name, c.GetAction(), want.route)
		}
		if c.GetCompletionsEndpoint() != want.endpoint {
			t.Errorf("/%s completions = %q, want %q", want.name, c.GetCompletionsEndpoint(), want.endpoint)
		}
		// The declared path is served.
		a.expect(200, "ops", "GET", strings.TrimPrefix(c.GetCompletionsEndpoint(), "/api/v1")+"?q=&limit=1", "", "")
	}
}

func TestCompletionsNeedAuthentication(t *testing.T) {
	a := newCommandsAPI(t, "org/app")
	for _, path := range []string{"/commands", completionsPath("repos", "org/app", 5), completionsPath("pulls", "org/app#1", 5)} {
		w := httptest.NewRecorder()
		a.router.ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1"+path, nil))
		if w.Code != http.StatusUnauthorized || strings.Contains(w.Body.String(), "org/app") {
			t.Errorf("GET %s without a token = %d %s, want 401", path, w.Code, w.Body.String())
		}
	}
}

func TestCompletionRequestBounds(t *testing.T) {
	a := newCommandsAPI(t)
	for _, kind := range []string{"repos", "pulls"} {
		for _, q := range []string{"", strings.Repeat("a", 256), strings.Repeat("é", 128)} {
			a.expect(200, "ops", "GET", completionsPath(kind, q, 15), "", "{}")
		}
		for _, q := range []string{strings.Repeat("a", 257), strings.Repeat("é", 129), "\xff", "a\x00"} {
			a.expect(400, "ops", "GET", completionsPath(kind, q, 15), "", "invalid_request")
		}
		for _, limit := range []string{"", "0", "-1", "16", "x", "1.5"} {
			a.expect(400, "ops", "GET", "/commands/"+kind+"/completions?q=a&limit="+limit, "", "invalid_request")
		}
		a.expect(400, "ops", "GET", "/commands/"+kind+"/completions?q=a", "", "invalid_request")
	}
}

func TestRepoCompletions(t *testing.T) {
	a := newCommandsAPI(t, "org/webapp", "app-tools", "org/app-two", "org/app", "secret/app", "org/App")

	a.wantIDs("kazw", "repos", "org/app", 15, "org/app", "org/App", "org/app-two")
	a.wantIDs("kazw", "repos", "org/App", 15, "org/App", "org/app", "org/app-two")
	a.wantIDs("kazw", "repos", "APP", 15, "app-tools", "org/App", "org/app", "org/app-two", "secret/app", "org/webapp")
	a.wantIDs("kazw", "repos", "app", 2, "app-tools", "org/App")
	a.wantIDs("kazw", "repos", "nothing", 15)

	// Only what the caller may read, also for an exact name.
	a.wantIDs("ops", "repos", "", 15, "org/App", "org/app", "org/app-two", "org/webapp")
	for _, q := range []string{"secret/app", "secret", "app-tools"} {
		a.wantIDs("ops", "repos", q, 15)
	}
	a.wantIDs("boss", "repos", "", 15)
	if body := a.expect(200, "ops", "GET", completionsPath("repos", "app", 15), "", ""); strings.Contains(body, "secret") {
		t.Errorf("leaks a private repository: %s", body)
	}

	want := &commonv1.SlashCommandCompletion{
		Id: "secret/app", Label: "secret/app", Subtitle: "About secret/app", Badge: "private", Tone: "neutral", Route: "/repos/secret/app",
	}
	if got := a.complete("kazw", "repos", "secret/app", 1); len(got) != 1 || !proto.Equal(got[0], want) {
		t.Errorf("item = %v, want %v", got, want)
	}
}

func TestPullCompletions(t *testing.T) {
	a := newCommandsAPI(t, "org/app", "org/app-two", "secret/app")
	const open, merged, closed = domain.PullRequestStatusOpen, domain.PullRequestStatusMerged, domain.PullRequestStatusClosed
	a.pull("org/app", "Add a page", merged)
	for i := 2; i <= 9; i++ {
		a.pull("org/app", "Filler", closed)
	}
	a.pull("org/app", "Ten", closed)
	a.pull("org/app", "Eleven", open)
	a.pull("org/app-two", "Follow-up to secret/app#1", open)
	a.pull("secret/app", "Hidden page", open)

	// The exact match first, although it is merged and others are open.
	a.wantIDs("ops", "pulls", "org/app#1", 15, "org/app#1", "org/app#11", "org/app#10")
	a.wantIDs("ops", "pulls", "org/app#1", 1, "org/app#1")
	a.wantIDs("ops", "pulls", " org/app#11 ", 15, "org/app#11")

	// A complete reference that doesn't exist has no answer, not a similar one.
	for _, q := range []string{"org/app#12", "org/app#01", "org/ap#1", "org/app#99999999999999999999"} {
		a.wantIDs("ops", "pulls", q, 15)
	}

	// Within one repository, the open ones first.
	a.wantIDs("ops", "pulls", "org/app#", 1, "org/app#11")
	a.wantIDs("ops", "pulls", "org/app#PAGE", 15, "org/app#1")
	if got := a.complete("ops", "pulls", "org/app#", 15); len(got) != 11 {
		t.Errorf("org/app# = %d items, want 11", len(got))
	}

	// By title, number and repository name.
	a.wantIDs("ops", "pulls", "add a", 15, "org/app#1")
	a.wantIDs("ops", "pulls", "#11", 15, "org/app#11")
	a.wantIDs("ops", "pulls", "11", 15, "org/app#11")
	a.wantIDs("ops", "pulls", "app-two", 15, "org/app-two#1")
	if got := a.complete("ops", "pulls", "", 15); len(got) != 12 || got[0].GetBadge() != "open" || got[1].GetBadge() != "open" || got[2].GetBadge() == "open" {
		t.Errorf("all = %v, want 12 with the 2 open ones first", got)
	}
	if got := a.complete("ops", "pulls", "org", 3); len(got) != 3 {
		t.Errorf("limit 3 = %d items", len(got))
	}

	// Nothing of a repository the caller may not read, also for an exact reference.
	a.wantIDs("ops", "pulls", "secret/app#1", 15)
	a.wantIDs("ops", "pulls", "hidden", 15)
	a.wantIDs("kazw", "pulls", "secret/app#1", 15, "secret/app#1")
	a.wantIDs("boss", "pulls", "", 15)
	// Pull requests need pr:read too.
	a.wantIDs("bot", "pulls", "org/app#1", 15)

	want := &commonv1.SlashCommandCompletion{
		Id: "org/app#1", Label: "org/app#1 — Add a page", Subtitle: "feat/x → main · writer", Badge: "merged", Tone: "info", Route: "/repos/org/app/pulls/1",
	}
	if got := a.complete("ops", "pulls", "org/app#1", 1); len(got) != 1 || !proto.Equal(got[0], want) {
		t.Errorf("item = %v, want %v", got, want)
	}
}

func TestRepoRoute(t *testing.T) {
	for name, want := range map[string]string{"app": "/repos/app", "org/a.b_c": "/repos/org/a.b_c", "org/é": "/repos/org/%C3%A9"} {
		if got := repoRoute(name); got != want {
			t.Errorf("repoRoute(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestCompletionText(t *testing.T) {
	if got := completionText(" a\n\tb \x1b[31mc\x1b[0m"); got != "a b c" {
		t.Errorf("one line = %q", got)
	}
	if got := []rune(completionText(strings.Repeat("é", 500))); len(got) != maxCompletionText || got[len(got)-1] != '…' {
		t.Errorf("long text = %d characters", len(got))
	}
}
