package postgres

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"sync"
	"testing"
)

func migrateUp(st *Store) error {
	p, err := migrationsOf(st.db)
	if err != nil {
		return err
	}
	_, err = p.Up(context.Background())
	return err
}

func migrateDownTo(st *Store, version int64) error {
	p, err := migrationsOf(st.db)
	if err != nil {
		return err
	}
	_, err = p.DownTo(context.Background(), version)
	return err
}

// Servers in one process can migrate their databases at the same time.
func TestOpenAtTheSameTime(t *testing.T) {
	dsn := os.Getenv("COMBINE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("COMBINE_TEST_POSTGRES_DSN not set")
	}
	st, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	var opens sync.WaitGroup
	defer opens.Wait()
	for n := range 3 {
		name := fmt.Sprintf("combine_same_time_%d_%d", os.Getpid(), n)
		if _, err := st.db.ExecContext(t.Context(), "CREATE DATABASE "+name); err != nil {
			t.Fatal(err)
		}
		defer st.db.ExecContext(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)") //nolint:errcheck
		other := *u
		other.Path = "/" + name
		opens.Go(func() {
			s, err := Open(other.String())
			if err != nil {
				t.Error(err)
				return
			}
			defer s.Close()
			if _, err := s.ListRepos(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
	opens.Wait()
}
