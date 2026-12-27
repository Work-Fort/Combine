package stats

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	"go.yaml.in/yaml/v3"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
	"github.com/Work-Fort/Combine/tests/testports"
)

type fixedSpace struct{}

func (fixedSpace) Usage(context.Context) (int64, error)  { return 8, nil }
func (fixedSpace) Budget(context.Context) (int64, error) { return 10, nil }

func TestSpaceMetrics(t *testing.T) {
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	be := backend.New(t.Context(), st, backend.BackendConfig{DataDir: t.TempDir(), Ports: testports.New(t.TempDir())}, log.New(io.Discard))
	if err := be.Settings().Set(t.Context(), domain.SettingActor{}, map[string]string{domain.SettingWebBundleBudget: "1MiB"}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateWebBundleObject(t.Context(), "prj", "a", 1000, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateWebBundleUpload(t.Context(), &domain.WebBundleUpload{
		ID: "upl", WebBundleJob: domain.WebBundleJob{ProjectID: "prj"}, Files: []domain.WebBundleContent{{SHA256: "a", Size: 1000}, {SHA256: "b", Size: 24}},
	}); err != nil {
		t.Fatal(err)
	}

	ctx := WithAppState(t.Context(), fixedSpace{})
	ctx = backend.WithContext(domain.WithStoreContext(config.WithContext(ctx, config.DefaultConfig()), st), be)
	s, err := NewStatsServer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.server.Handler.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/metrics", nil))
	body := rec.Body.String()
	for _, want := range []string{
		"\ncombine_web_bundle_storage_used_bytes 1024\n", "\ncombine_web_bundle_storage_budget_bytes 1.048576e+06\n",
		"\ncombine_app_state_storage_used_bytes 8\n", "\ncombine_app_state_storage_budget_bytes 10\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %q", want)
		}
	}

	// The alert rules only use metrics that exist.
	data, err := os.ReadFile("../../../docs/prometheus/combine.rules.yml")
	if err != nil {
		t.Fatal(err)
	}
	var rules struct {
		Groups []struct {
			Rules []struct{ Alert, Expr string }
		}
	}
	if err := yaml.Unmarshal(data, &rules); err != nil || len(rules.Groups) == 0 || len(rules.Groups[0].Rules) == 0 {
		t.Fatalf("rules = %+v, %v", rules, err)
	}
	for _, g := range rules.Groups {
		for _, r := range g.Rules {
			names := regexp.MustCompile(`combine_\w+`).FindAllString(r.Expr, -1)
			if len(names) == 0 {
				t.Errorf("%s uses no metric", r.Alert)
			}
			for _, name := range names {
				if !strings.Contains(body, "\n"+name+" ") {
					t.Errorf("%s uses the unknown metric %s", r.Alert, name)
				}
			}
		}
	}
}
