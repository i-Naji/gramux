package main

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/private/privatetest"
	"github.com/i-Naji/gramux/internal/store/sqlite/sqlitetest"
	"github.com/i-Naji/gramux/internal/testkit"
)

func TestCompact(t *testing.T) {
	w := removalWorld(t, nil)
	seedRemoval(t, w, false)
	file := w.load().Database
	db := testkit.DBAt(t, file)
	for _, q := range []string{
		`INSERT INTO chat (user_id,ns,peer_id,kind,title) VALUES (9,'user',1,'user',zeroblob(2097152))`,
		`DELETE FROM chat WHERE user_id=9`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	want := sqlitetest.Contents(t, db.DB)
	db.Close()
	before, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	out := w.must("compact", "--config", w.cfg)
	after, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	privatetest.Want(t, file)
	if after.Size() >= before.Size() {
		t.Fatalf("before %d after %d mode %v", before.Size(), after.Size(), after.Mode())
	}
	contains(t, out, fmt.Sprint(before.Size()), fmt.Sprint(after.Size()))
	if wal, err := os.Stat(file + "-wal"); err == nil && wal.Size() != 0 {
		t.Fatal("WAL not truncated")
	}
	if got := sqlitetest.Contents(t, sqlitetest.OpenFile(t, file)); !slices.Equal(got, want) {
		t.Fatal("compact changed rows")
	}
}

func TestCompactRefusesOldOrMissing(t *testing.T) {
	w := removalWorld(t, nil)
	file := w.load().Database
	if _, err := w.run("compact", "--config", w.cfg); err == nil {
		t.Fatal("created database")
	}
	sqlitetest.WrongVersion(t, file)
	before := fileText(t, file)
	for _, args := range [][]string{{"compact"}, {"account", "remove", "first", "--yes"}} {
		if _, err := w.run(append(args, "--config", w.cfg)...); err == nil || !strings.Contains(err.Error(), "unsupported database version") || fileText(t, file) != before {
			t.Fatalf("%v: %v", args, err)
		}
	}
}
