package stats

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
)

type pingStore struct {
	domain.Store
	err error
}

func (s pingStore) Ping(context.Context) error { return s.err }

func scrape(t *testing.T, store domain.Store) string {
	t.Helper()
	ctx := config.WithContext(context.Background(), config.DefaultConfig())
	if store != nil {
		ctx = domain.WithStoreContext(ctx, store)
	}
	s, err := NewStatsServer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.server.Handler.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/metrics", nil))
	body, _ := io.ReadAll(rec.Body)
	return string(body)
}

func TestLivenessMetrics(t *testing.T) {
	body := scrape(t, pingStore{})
	for _, want := range []string{
		"combine_database_up 1",
		`combine_build_info{commit="unknown",goversion="` + runtime.Version() + `",version="dev"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %q", want)
		}
	}

	// A second server replaces the collectors and reports its own store.
	if body := scrape(t, pingStore{err: errors.New("down")}); !strings.Contains(body, "combine_database_up 0") {
		t.Errorf("database down: metrics lack combine_database_up 0")
	}
	if body := scrape(t, nil); !strings.Contains(body, "combine_database_up 0") {
		t.Errorf("no store: metrics lack combine_database_up 0")
	}
}
