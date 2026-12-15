package sqlite

import (
	"database/sql"
	"slices"
	"testing"
)

// For the tests: Migrate with other steps, and OpenExisting once it has
// looked.
var (
	MigrateWith = migrate
	OpenAsItIs  = open
)

// Baseline is the oldest version that an upgrade starts from.
const Baseline = baseline

// Migrations are the steps of now.
func Migrations() []Migration { return slices.Clone(migrations) }

// NextVersion adds a step until the test ends, so that a database of this
// build is an old one.
func NextVersion(t *testing.T) {
	was, before := migrations, version
	t.Cleanup(func() { migrations, version = was, before })
	migrations = append(slices.Clone(was), Migration{version + 1, "next", func(tx *sql.Tx) error {
		_, err := tx.Exec(`ALTER TABLE audit ADD COLUMN later TEXT NOT NULL DEFAULT ''`)
		return err
	}})
	version++
}
