package app

import (
	"context"
	"io/fs"

	"github.com/shutthegoatup/prospector/migrations"
)

func (s *Store) migrate() error {
	return s.migrateWith(migrations.Numbered, ".")
}

func (s *Store) migrateWith(files fs.FS, dir string) error {
	db, err := s.DB.DB()
	if err != nil {
		return err
	}
	numbered, err := fs.Sub(files, dir)
	if err != nil {
		return err
	}
	if err := migrations.Up(context.Background(), db, numbered); err != nil {
		return err
	}
	s.oneNameWhateverItsCapitals()
	s.IndexSearch()
	return nil
}
