package hive

import (
	"io"
	"net/http"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

const historyDoc = `{"etag":"e-1","teams":[{"id":"t1","slug":"eng","created_seq":"1","creation_history_digest":"h1"}],` +
	`"directory_epoch":"ep","team_creation_watermark":"2","team_creation_digest":"h2"}`

// FreshTeams never takes the stored copy or a 304 for an answer.
func TestFreshTeams(t *testing.T) {
	body, status, requests := historyDoc, http.StatusOK, 0
	s, st, _ := newHive(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path != directoryPath {
			t.Errorf("path = %s", r.URL.Path)
		}
		if r.Header.Get("If-None-Match") != "" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
	ctx := t.Context()
	if err := s.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		snap, err := s.FreshTeams(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if snap.Tip == nil || *snap.Tip != (domain.TeamHistoryTip{Epoch: "ep", Seq: 2, Digest: "h2"}) ||
			len(snap.Teams) != 1 || snap.Teams[0].CreatedSeq != 1 || snap.Teams[0].CreationHistoryDigest != "h1" {
			t.Errorf("snapshot = %+v", snap)
		}
	}
	if requests != 3 {
		t.Errorf("%d requests", requests)
	}
	if d, err := st.GetTeamDirectory(ctx); err != nil || d.Teams[0].CreatedSeq != 1 || d.Teams[0].CreationHistoryDigest != "h1" {
		t.Errorf("stored = %+v, %v", d, err)
	}

	// The teams of an older Hive are good, but prove nothing. 0 isn't the same as missing.
	for name, c := range map[string]struct {
		body string
		tip  bool
	}{
		"older Hive":   {`{"etag":"e","teams":[],"team_count":0}`, false},
		"no epoch":     {`{"etag":"e","teams":[],"team_creation_watermark":"0","team_creation_digest":"h0"}`, false},
		"no watermark": {`{"etag":"e","teams":[],"directory_epoch":"ep","team_creation_digest":"h0"}`, false},
		"no digest":    {`{"etag":"e","teams":[],"directory_epoch":"ep","team_creation_watermark":"0"}`, false},
		"too high":     {`{"etag":"e","teams":[],"directory_epoch":"ep","team_creation_watermark":"18446744073709551615","team_creation_digest":"h"}`, false},
		"no teams yet": {`{"etag":"e","teams":[],"directory_epoch":"ep","team_creation_watermark":"0","team_creation_digest":"h0"}`, true},
	} {
		body = c.body
		if snap, err := s.FreshTeams(ctx); err != nil || (snap.Tip != nil) != c.tip {
			t.Errorf("%s: %+v, %v", name, snap, err)
		}
	}
	status = http.StatusBadGateway
	if snap, err := s.FreshTeams(ctx); err == nil {
		t.Errorf("snapshot = %+v from a Hive that fails", snap)
	}
}

func TestTeamCheckpoint(t *testing.T) {
	status, body := http.StatusOK, `{"directory_epoch":"ep","history_digest":"h0","team_creation_digest":"h0"}`
	query := ""
	s, _, _ := newHive(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/directory/teams/history-checkpoint" {
			t.Errorf("path = %s", r.URL.Path)
		}
		query = r.URL.RawQuery
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
	got, err := s.TeamCheckpoint(t.Context(), 0)
	if want := (domain.TeamHistoryCheckpoint{Tip: domain.TeamHistoryTip{Epoch: "ep", Digest: "h0"}, Digest: "h0"}); err != nil || *got != want || query != "seq=0" {
		t.Errorf("checkpoint 0 = %+v, %v (%s)", got, err, query)
	}
	body = `{"directory_epoch":"ep","team_creation_watermark":"7","seq":"3","history_digest":"h3","team_creation_digest":"h7"}`
	got, err = s.TeamCheckpoint(t.Context(), 3)
	if want := (domain.TeamHistoryCheckpoint{Tip: domain.TeamHistoryTip{Epoch: "ep", Seq: 7, Digest: "h7"}, Seq: 3, Digest: "h3"}); err != nil || *got != want || query != "seq=3" {
		t.Errorf("checkpoint 3 = %+v, %v (%s)", got, err, query)
	}
	for _, status = range []int{http.StatusBadRequest, http.StatusNotFound, http.StatusServiceUnavailable} {
		if got, err := s.TeamCheckpoint(t.Context(), 3); err == nil {
			t.Errorf("%d: %+v", status, got)
		}
	}
}
