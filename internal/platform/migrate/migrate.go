// Package migrate runs the SQL migrations embedded in the binary, forward-only, against the
// Postgres named by DATABASE_URL (RFC §11b.ii). It is invoked:
//   - pre-start on Brimble (via `cmd/migrate up`) so a bad migration FAILS THE DEPLOY and never
//     serves, and
//   - from tests to bring a throwaway database up to head.
//
// Migrations are the ONLY schema authority — the app connectors never create or alter schema.
// Files live in ./migrations as golang-migrate pairs: NNNNNN_name.up.sql / .down.sql.
package migrate

import (
	"embed"
	"errors"
	"fmt"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/pgx/v5" // registers the "pgx5://" driver
	"github.com/golang-migrate/migrate/v4/source/iofs"
)

//go:embed migrations/*.sql
var files embed.FS

// newMigrator builds a migrate instance over the embedded files and the given DSN. golang-migrate
// opens its own single connection via the pgx stdlib driver (migrations are a one-shot, so pool
// semantics don't matter here).
func newMigrator(databaseURL string) (*migrate.Migrate, error) {
	src, err := iofs.New(files, "migrations")
	if err != nil {
		return nil, fmt.Errorf("migrate: load embedded sources: %w", err)
	}
	m, err := migrate.NewWithSourceInstance("iofs", src, "pgx5://"+trimScheme(databaseURL))
	if err != nil {
		return nil, fmt.Errorf("migrate: open database: %w", err)
	}
	return m, nil
}

// Up applies all pending migrations. A no-op (already at head) is success, not an error.
func Up(databaseURL string) error {
	m, err := newMigrator(databaseURL)
	if err != nil {
		return err
	}
	defer m.Close()
	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("migrate up: %w", err)
	}
	return nil
}

// Down rolls back one step. Used in tests/ops; never run automatically pre-start.
func Down(databaseURL string, steps int) error {
	m, err := newMigrator(databaseURL)
	if err != nil {
		return err
	}
	defer m.Close()
	if err := m.Steps(-steps); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("migrate down %d: %w", steps, err)
	}
	return nil
}

// Drop removes everything (TEST ONLY — brings a throwaway DB back to empty). Guarded by the
// caller; this package offers it only for integration-test teardown.
func Drop(databaseURL string) error {
	m, err := newMigrator(databaseURL)
	if err != nil {
		return err
	}
	defer m.Close()
	if err := m.Drop(); err != nil {
		return fmt.Errorf("migrate drop: %w", err)
	}
	return nil
}

// Version reports the current migration version and dirty state.
func Version(databaseURL string) (uint, bool, error) {
	m, err := newMigrator(databaseURL)
	if err != nil {
		return 0, false, err
	}
	defer m.Close()
	v, dirty, err := m.Version()
	if err != nil && !errors.Is(err, migrate.ErrNilVersion) {
		return 0, false, err
	}
	return v, dirty, nil
}

// trimScheme strips a leading postgres:// or postgresql:// so we can re-prefix with pgx5:// (the
// scheme golang-migrate's pgx/v5 driver registers under). Any other DSN form is passed through.
func trimScheme(url string) string {
	for _, p := range []string{"postgres://", "postgresql://", "pgx5://", "pgx://"} {
		if len(url) >= len(p) && url[:len(p)] == p {
			return url[len(p):]
		}
	}
	return url
}
