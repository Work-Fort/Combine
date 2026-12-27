package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

// fill sets every field of a struct, so that a field a conversion forgets
// shows as missing.
func fill(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(v.Elem())
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(v.Index(0))
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			v.Set(reflect.ValueOf(time.Date(2026, 12, 23, 10, 0, 0, 5e8, time.UTC)))
			return
		}
		for i := range v.NumField() {
			fill(v.Field(i))
		}
	case reflect.String:
		v.SetString("text")
	case reflect.Int, reflect.Int32, reflect.Int64:
		v.SetInt(7)
	case reflect.Bool:
		v.SetBool(true)
	default:
		panic("fill: " + v.Type().String())
	}
}

func filled[T any]() T {
	var v T
	fill(reflect.ValueOf(&v).Elem())
	return v
}

// normalize makes the plain JSON form of an answer comparable with its Proto
// form: integers of 64 bits are strings there.
func normalize(v any, m protoreflect.MessageDescriptor) any {
	obj := v.(map[string]any)
	for i := range m.Fields().Len() {
		fd := m.Fields().Get(i)
		name := string(fd.Name())
		one := func(v any) any {
			if fd.Kind() == protoreflect.Int64Kind {
				return v.(json.Number).String()
			}
			if fd.Message() != nil && fd.Message().FullName() != "google.protobuf.Timestamp" {
				return normalize(v, fd.Message())
			}
			return v
		}
		val, ok := obj[name]
		switch {
		case !ok:
		case fd.IsList():
			for i, item := range val.([]any) {
				val.([]any)[i] = one(item)
			}
		default:
			obj[name] = one(val)
		}
	}
	return obj
}

func decodeAny(t *testing.T, body []byte) any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return v
}

// Every field of the former plain JSON answers is in the Proto ones, with the
// same name and value, and the generated type reads them back.
func TestRepoAnswersKeepEveryField(t *testing.T) {
	checks, jobLog := filled[backend.ForgeChecksResult](), filled[backend.ForgeJobLog]()
	pr, list := filled[domain.ForgePR](), filled[backend.ForgePRList]()
	review, merge := filled[domain.ForgePRReviewResult](), filled[backend.ForgePRMergeOutput]()
	publish, pull := filled[backend.PublishResult](), filled[*domain.PullRequest]()
	store, yes := openTestStore(t), true
	oldPull, newPull := prToResponse(t.Context(), store, pull), pullRequestToProto(t.Context(), store, pull)
	// Set by the handlers, or looked up.
	oldPull.Mergeable, oldPull.MergeBaseSHA = &yes, "text"
	newPull.Mergeable, newPull.MergeBaseSha = &yes, "text"
	for _, ref := range []*identityRef{&oldPull.Author, oldPull.MergedBy, oldPull.Assignee} {
		ref.Username = "alice"
	}
	for _, ref := range []*combinev1.UserRef{newPull.Author, newPull.MergedBy, newPull.Assignee} {
		ref.Username = "alice"
	}
	for _, tc := range []struct {
		plain  any
		answer proto.Message
	}{
		{checks, ciChecksToProto(&checks)},
		{jobLog, ciJobLogToProto(&jobLog)},
		{pr, upstreamPRToProto(pr)},
		{list, upstreamPRListToProto(&list)},
		{review, upstreamReviewToProto(&review)},
		{merge, upstreamMergeToProto(&merge)},
		{publish, publishToProto(&publish)},
		{oldPull, newPull},
	} {
		body, err := marshalAnswer(tc.answer)
		if err != nil {
			t.Fatal(err)
		}
		plain, err := json.Marshal(tc.plain)
		if err != nil {
			t.Fatal(err)
		}
		desc := tc.answer.ProtoReflect().Descriptor()
		// ProtoJSON writes fractions of a second with 3, 6 or 9 digits.
		want := normalize(decodeAny(t, []byte(strings.ReplaceAll(string(plain), "00.5Z", "00.500Z"))), desc)
		if got := decodeAny(t, body); !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got %v\nwant %v", desc.Name(), got, want)
		}
		back := tc.answer.ProtoReflect().New().Interface()
		if err := wire.Unmarshal(body, back); err != nil || !proto.Equal(back, tc.answer) {
			t.Errorf("%s reads back as %v (%v)", desc.Name(), back, err)
		}
	}
}

// The issue, comment, pull request and list answers, as served.
func TestIssueAndPullRequestAnswers(t *testing.T) {
	router := newPolicyRouter(t, openTestStore(t), policy.Bootstrap{Admins: []string{"root"}}, backend.BackendConfig{}, log.Default())
	call := func(want int, method, path, body string) []byte {
		t.Helper()
		r := httptest.NewRequestWithContext(t.Context(), method, "/api/v1/repos"+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer root")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("%s %s = %d %s, want %d: %s", method, path, w.Code, w.Header().Get("Content-Type"), want, w.Body)
		}
		return w.Body.Bytes()
	}
	read := func(body []byte, m proto.Message) {
		t.Helper()
		if err := wire.Unmarshal(body, m); err != nil {
			t.Fatalf("%v: %s", err, body)
		}
		if again, err := wire.Marshal(m); err != nil || string(again) != string(body) {
			t.Errorf("answer %s isn't the wire form %s (%v)", body, again, err)
		}
	}
	// one returns the only element of a list answer.
	one := func(body []byte) []byte {
		t.Helper()
		var list []json.RawMessage
		if err := json.Unmarshal(body, &list); err != nil || len(list) != 1 {
			t.Fatalf("list = %s (%v), want one element", body, err)
		}
		return list[0]
	}
	call(201, "POST", "", `{"name":"app"}`)
	for _, path := range []string{"/app/issues", "/app/pulls"} {
		if body := call(200, "GET", path, ""); string(body) != "[]" {
			t.Errorf("empty %s = %s", path, body)
		}
	}

	var created, issue, listed combinev1.Issue
	body := call(201, "POST", "/app/issues", `{"title":"T"}`)
	read(body, &created)
	if strings.Contains(string(body), `"labels"`) || strings.Contains(string(body), `"body"`) || !strings.Contains(string(body), `"number":"1"`) {
		t.Errorf("issue = %s, want no empty fields and number as a string", body)
	}
	if created.Author.GetUsername() != "root" || created.CreatedAt == nil || created.ClosedAt != nil || created.Assignee != nil {
		t.Errorf("issue = %v", &created)
	}
	read(call(200, "PATCH", "/app/issues/1", `{"status":"closed","labels":["bug"],"assignee_id":"`+created.Author.GetId()+`"}`), &issue)
	if issue.Status != "closed" || issue.ClosedAt == nil || issue.Assignee.GetUsername() != "root" || len(issue.Labels) != 1 {
		t.Errorf("closed issue = %v", &issue)
	}
	read(call(200, "GET", "/app/issues/1", ""), &issue)
	read(one(call(200, "GET", "/app/issues", "")), &listed)
	if !proto.Equal(&issue, &listed) {
		t.Errorf("listed issue = %v, want %v", &listed, &issue)
	}

	var comment, listedComment combinev1.IssueComment
	read(call(201, "POST", "/app/issues/1/comments", `{"body":"Hi"}`), &comment)
	read(one(call(200, "GET", "/app/issues/1/comments", "")), &listedComment)
	if comment.Id == 0 || comment.Body != "Hi" || comment.Author.GetUsername() != "root" || comment.CreatedAt == nil || listedComment.Id != comment.Id {
		t.Errorf("comment = %v, listed %v", &comment, &listedComment)
	}

	var pr, listedPR combinev1.PullRequest
	read(call(201, "POST", "/app/pulls", `{"title":"T","source_branch":"f","target_branch":"main"}`), &pr)
	if pr.Number != 2 || pr.Status != "open" || pr.SourceBranch != "f" || pr.Author.GetUsername() != "root" || pr.Mergeable != nil || pr.MergeMethod != nil {
		t.Errorf("pull request = %v", &pr)
	}
	read(call(200, "PATCH", "/app/pulls/2", `{"status":"closed"}`), &pr)
	read(one(call(200, "GET", "/app/pulls", "")), &listedPR)
	if pr.Status != "closed" || pr.ClosedAt == nil || listedPR.Number != 2 {
		t.Errorf("closed pull request = %v, listed %v", &pr, &listedPR)
	}
}

// A mergeable of false is known, so it is sent.
func TestPullRequestAnswerNotMergeable(t *testing.T) {
	no := false
	for _, m := range []proto.Message{&combinev1.PullRequest{Mergeable: &no}, upstreamPRToProto(domain.ForgePR{Mergeable: &no})} {
		if body, err := marshalAnswer(m); err != nil || !strings.Contains(string(body), `"mergeable":false`) || strings.Contains(string(body), "_at") {
			t.Errorf("answer = %s (%v), want mergeable false and no times", body, err)
		}
	}
}

// CI logs and git data may hold bytes that are not UTF-8.
func TestAnswerWithInvalidUTF8(t *testing.T) {
	bad, good := "a\xffb", "a\uFFFDb"
	jobLog := &combinev1.CiJobLog{
		Log: bad, Excerpt: []string{"ok", bad}, Job: &combinev1.CiJob{Name: bad, StartedAt: timestamppb.New(time.Unix(1, 0))},
		Steps: []*combinev1.CiJobStep{{Name: bad}},
	}
	w := httptest.NewRecorder()
	writeProto(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil), http.StatusOK, jobLog)
	var got combinev1.CiJobLog
	if err := wire.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
		t.Fatalf("%d %s: %v", w.Code, w.Body, err)
	}
	if got.Log != good || got.Excerpt[1] != good || got.Job.Name != good || got.Steps[0].Name != good || got.Job.StartedAt.GetSeconds() != 1 {
		t.Errorf("log = %v", &got)
	}
	if jobLog.Log != bad {
		t.Error("the message itself was changed")
	}
}
