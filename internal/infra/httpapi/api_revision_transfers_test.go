package web

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

// What the contract says about calls that its vectors can't express.
func TestRevisionTransferAPI(t *testing.T) {
	v := readTransferVectors(t)
	w := newTransferWorld(t, v)
	calls := v.calls(t, "imported")
	for i := range calls[:len(calls)-1] {
		rec := w.do(&calls[i])
		w.like(rec.Body.Bytes(), calls[i].Body)
	}
	good := calls[len(calls)-1]
	w.call = &good
	w.grant(w.target, good.Caller, good.Grants)
	send := func(kind string, body io.Reader, query string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/repos/app/revision-imports"+query, body)
		r.Header.Set("Content-Type", kind)
		r.Header.Set("Authorization", "Bearer "+good.Caller)
		rec := httptest.NewRecorder()
		w.target.router.ServeHTTP(rec, r)
		return rec
	}
	type part struct{ name, kind, body string }
	form := func(parts ...part) (string, io.Reader) {
		var b bytes.Buffer
		mw := multipart.NewWriter(&b)
		for _, p := range parts {
			to, _ := mw.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="` + p.name + `"`}, "Content-Type": {p.kind}})
			_, _ = io.WriteString(to, p.body)
		}
		_ = mw.Close()
		return mw.FormDataContentType(), &b
	}
	request := part{"request", "application/json", w.here(string(good.Request))}
	bundle := part{"bundle", gitBundleType, good.Upload}
	for name, c := range map[string]struct {
		parts []part
		field string
	}{
		"bundle first":    {[]part{bundle, request}, "request"},
		"no bundle":       {[]part{request}, "bundle"},
		"another part":    {[]part{request, bundle, bundle}, "body"},
		"type of bundle":  {[]part{request, {"bundle", "text/plain", good.Upload}}, "bundle"},
		"type of request": {[]part{{"request", "text/plain", request.body}, bundle}, "request"},
		"two values":      {[]part{{"request", "application/json", request.body + "{}"}, bundle}, "request"},
		"null":            {[]part{{"request", "application/json", "null"}, bundle}, "request"},
		"large request":   {[]part{{"request", "application/json", strings.Repeat(" ", maxTransferRequest) + request.body}, bundle}, "request"},
	} {
		kind, body := form(c.parts...)
		if rec := send(kind, body, ""); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"field":"`+c.field+`"`) {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if rec := send("application/json", strings.NewReader(request.body), ""); rec.Code != http.StatusBadRequest {
		t.Errorf("no form: %d %s", rec.Code, rec.Body)
	}
	kind, body := form(request, bundle)
	cut, _ := io.ReadAll(body)
	if rec := send(kind, bytes.NewReader(cut[:len(cut)-70]), ""); rec.Code != http.StatusBadRequest {
		t.Errorf("cut off: %d %s", rec.Code, rec.Body)
	}
	if rec := send(kind, bytes.NewReader(cut), "?url=https://x.test"); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"field":"url"`) {
		t.Errorf("query: %d %s", rec.Code, rec.Body)
	}
	if len(w.files.quarantine) != 0 {
		t.Errorf("a refused call left %v", w.files.quarantine)
	}
	if rec := send(kind, bytes.NewReader(cut), ""); rec.Code != http.StatusCreated {
		t.Errorf("good: %d %s", rec.Code, rec.Body)
	}

	// Without a policy nobody has these rights, although everything else is allowed then.
	st := openTestStore(t)
	if err := st.CreateRepo(t.Context(), &domain.Repo{Name: "app"}); err != nil {
		t.Fatal(err)
	}
	open := newRoutes(t.Context(), NewHTTPAuth(HTTPAuthOptions{OIDCValidator: callerToken{}, Store: st}), nil)
	r := httptest.NewRequestWithContext(domain.WithStoreContext(t.Context(), st), http.MethodGet, "/api/v1/repos/app/revision-imports", nil)
	r.Header.Set("Authorization", "Bearer x")
	rec := httptest.NewRecorder()
	open.ServeHTTP(rec, r)
	if rec.Code < 400 {
		t.Errorf("without a policy: %d %s", rec.Code, rec.Body)
	}

	// A bundle isn't compressed on its way, other answers are.
	h := transferBundleHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "plain") }),
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "compressed") }))
	for path, want := range map[string]string{"/api/v1/revision-offers/o/bundle": "plain", "/api/v1/revision-offers/o": "compressed", "/api/v1/repos/x/bundle": "compressed"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		if rec.Body.String() != want {
			t.Errorf("%s is %s", path, rec.Body)
		}
	}
}
