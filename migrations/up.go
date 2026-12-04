package migrations

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"

	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

// baseline is the schema as AutoMigrate had built it when goose took over. A database
// that already has its tables, which AutoMigrate made, is only recorded at version 1.
var baseline = goose.NewGoMigration(1, &goose.GoFunc{RunTx: func(ctx context.Context, tx *sql.Tx) error {
	var orgs sql.NullString
	if err := tx.QueryRowContext(ctx, "select to_regclass('orgs')::text").Scan(&orgs); err != nil {
		return err
	}
	if orgs.Valid {
		return nil
	}
	_, err := tx.ExecContext(ctx, Baseline)
	return err
}}, nil)

// Up brings db's schema up to date: the baseline, then each of numbered not yet applied.
func Up(ctx context.Context, db *sql.DB, numbered fs.FS) error {
	// Several servers can start on one database at once; one migrates while the others wait.
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return err
	}
	p, err := goose.NewProvider(goose.DialectPostgres, db, numbered,
		goose.WithGoMigrations(baseline), goose.WithSessionLocker(locker), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		return err
	}
	if _, err := p.Up(ctx); err != nil {
		return fmt.Errorf("migrating the database: %w", err)
	}
	return nil
}
