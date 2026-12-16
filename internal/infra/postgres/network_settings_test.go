package postgres

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Set COMBINE_TEST_POSTGRES_DSN to a disposable database to run.
func TestNetworkSettings(t *testing.T) {
	dsn := os.Getenv("COMBINE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("COMBINE_TEST_POSTGRES_DSN not set")
	}
	s, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(t.Context(), "DELETE FROM network_settings; DELETE FROM network_setting_changes"); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()

	if _, err := s.GetNetworkSettings(ctx); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("never saved: %v", err)
	}
	for _, want := range []domain.NetworkSettings{
		{HTTPProxy: "http://a", HTTPSProxy: "http://b", NoProxy: "c", CABundle: "d"},
		{}, // saved as empty, which is not the same as never saved
	} {
		if err := s.SaveNetworkSettings(ctx, &want); err != nil {
			t.Fatal(err)
		}
		if got, err := s.GetNetworkSettings(ctx); err != nil || *got != want {
			t.Fatalf("settings = %+v, %v, want %+v", got, err, want)
		}
	}

	old := domain.NetworkSettingsChange{ID: "a", Actor: domain.SettingActor{ID: "id", Name: "alice", AuthMethod: "oidc"}, CreatedAt: time.Unix(1700000000, 0).UTC()}
	recent := old
	recent.ID = "b"
	// Both roll back with the transaction.
	fail := errors.New("fail")
	if err := s.Transaction(ctx, func(tx domain.Store) error {
		return errors.Join(tx.SaveNetworkSettings(ctx, &domain.NetworkSettings{NoProxy: "x"}), tx.CreateNetworkSettingsChange(ctx, &old), fail)
	}); !errors.Is(err, fail) {
		t.Fatal(err)
	}
	if got, err := s.GetNetworkSettings(ctx); err != nil || got.NoProxy != "" {
		t.Fatalf("after rollback: %+v, %v", got, err)
	}
	if err := errors.Join(s.CreateNetworkSettingsChange(ctx, &old), s.CreateNetworkSettingsChange(ctx, &recent)); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ListNetworkSettingsChanges(ctx, 10); err != nil || len(got) != 2 || *got[0] != recent || *got[1] != old {
		t.Fatalf("changes = %+v, %v", got, err)
	}
	if got, err := s.ListNetworkSettingsChanges(ctx, 1); err != nil || len(got) != 1 {
		t.Fatalf("limit ignored: %+v, %v", got, err)
	}
}
