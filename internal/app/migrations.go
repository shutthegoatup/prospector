package app

import (
	"context"
	"io/fs"

	"github.com/shutthegoatup/prospector/migrations"
)

func (s *Store) migrate(ctx context.Context) error {
	return s.migrateWith(ctx, migrations.Numbered, ".")
}

func (s *Store) migrateWith(ctx context.Context, files fs.FS, dir string) error {
	db, err := s.DB.DB()
	if err != nil {
		return err
	}
	numbered, err := fs.Sub(files, dir)
	if err != nil {
		return err
	}
	if err := migrations.Up(ctx, db, numbered); err != nil {
		return err
	}
	s.oneNameWhateverItsCapitals(ctx)
	s.IndexSearch(ctx)
	return nil
}
