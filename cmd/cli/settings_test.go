package cli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestSettingsCmd(t *testing.T) {
	t.Setenv("COMBINE_TOKEN", "cbk_testtoken")
	workers := &combinev1.Setting{Key: "git_maintenance_workers", Value: proto.String("lots"), Source: "database", Default: proto.String("2"), Description: "Workers", Error: "not a number"}
	list := &combinev1.ListSettingsResponse{Settings: []*combinev1.Setting{
		workers, {Key: "git_ref_format", Value: proto.String("files"), Source: "flag", Default: proto.String("reftable")},
	}}
	changes := &combinev1.ListSettingChangesResponse{Changes: []*combinev1.SettingChange{{
		Id: "1", Key: "git_ref_format", NewValue: "files", ActorName: "alice", AuthMethod: "oidc",
		CreatedAt: timestamppb.New(time.Date(2026, 12, 24, 1, 2, 3, 0, time.UTC)),
	}}}

	for _, tc := range []struct {
		args   []string
		call   string
		answer proto.Message
		want   string
	}{
		{[]string{"list"}, "GET /api/v1/settings", list, "git_maintenance_workers lots (invalid) database 2 git_ref_format files flag reftable"},
		{[]string{"list", "--json"}, "GET /api/v1/settings", list, `"settings": [`},
		{[]string{"get", "git_maintenance_workers"}, "GET /api/v1/settings/git_maintenance_workers", workers, "Value: lots Source: database Default: 2 Description: Workers Error: not a number"},
		{[]string{"set", "git_maintenance_workers", ""}, "PUT /api/v1/settings/git_maintenance_workers", workers, "Setting: git_maintenance_workers"},
		{[]string{"changes"}, "GET /api/v1/settings/changes", changes, "2026-12-24T01:02:03Z git_ref_format - files alice oidc"},
	} {
		body, err := wire.Marshal(tc.answer)
		if err != nil {
			t.Fatal(err)
		}
		var call string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			call = r.Method + " " + r.URL.Path
			_, _ = w.Write(body)
		}))
		out, err := runCLICmd(t, NewSettingsCmd(), "", append(tc.args, "--server-url", srv.URL)...)
		srv.Close()
		if got := strings.Join(strings.Fields(out), " "); err != nil || call != tc.call || !strings.Contains(got, tc.want) {
			t.Errorf("%v = %q (%v, called %s), want %q", tc.args, got, err, call, tc.want)
		}
	}
}
