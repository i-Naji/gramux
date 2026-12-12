package sqlite

import (
	"fmt"

	"github.com/i-Naji/gramux/internal/filelock"
)

// Lock takes the database at path for this process: its lock is the file
// <database>.lock. Whoever serves, upgrades or replaces sessions holds it, so
// no two of them work on one database. It fails at once, naming the holder,
// when another process has it. The database need not exist, but its folder
// must. Commands that only read, or make a single change, do without it.
func Lock(path string) (release func(), err error) {
	release, err = filelock.Beside(path)
	if err != nil {
		return nil, fmt.Errorf("database %s: %w", path, err)
	}
	return release, nil
}
