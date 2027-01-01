package postgres

import "context"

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
