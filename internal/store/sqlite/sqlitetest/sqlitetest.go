// Package sqlitetest makes databases as older builds left them, filled with
// rows, and compares what databases hold. The tests of every schema change
// upgrade them.
package sqlitetest

import (
	"database/sql"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	_ "modernc.org/sqlite" // the driver
)

// Features are what the configuration allowed. Up to version 2 a database had
// the tables of those, and kept them when one was turned off.
type Features struct{ Normal, Research, Mirror, Bots, Join bool }

// EveryFeatures is each combination of the features.
func EveryFeatures() []Features {
	var out []Features
	for n := range 32 {
		out = append(out, Features{n&1 != 0, n&2 != 0, n&4 != 0, n&8 != 0, n&16 != 0})
	}
	return out
}

func (f Features) String() string {
	var on []string
	for _, x := range []struct {
		name string
		set  bool
	}{{"normal", f.Normal}, {"research", f.Research}, {"mirror", f.Mirror}, {"bots", f.Bots}, {"join", f.Join}} {
		if x.set {
			on = append(on, x.name)
		}
	}
	if on == nil {
		return "light"
	}
	return strings.Join(on, "+")
}

// Old is a database of an older build.
type Old struct {
	Version  int // 0 to 2
	Features Features
	// NoAudit leaves out the audit log, approvals, OAuth and the tables of
	// bots, which came without a version of their own.
	NoAudit bool
}

func (o Old) String() string {
	s := fmt.Sprintf("version %d %v", o.Version, o.Features)
	if o.NoAudit {
		s += " before the audit log"
	}
	return s
}

// Write makes the database at path, with one row in every table.
func (o Old) Write(t testing.TB, path string) {
	t.Helper()
	db := OpenFile(t, path)
	script := `PRAGMA journal_mode = WAL;`
	if o.Version == 0 {
		script += firstJournal + hashSchema
	} else {
		script += hashSchema + actionSchema
	}
	if !o.NoAudit {
		script += auditSchema
	}
	f := o.Features
	if f.Normal {
		script += updatesSchema + chatSchema
	}
	if f.Research || f.Join || f.Mirror {
		script += sourcesSchema
	}
	if f.Research {
		script += outboxSchema + jobsSchema
	}
	if f.Mirror {
		script += mirrorSchema
	}
	if f.Bots {
		script += botSchema
	}
	if o.Version == 2 {
		if f.Normal {
			script += upgradeChats
		}
		script += upgradeV2
	}
	if _, err := db.Exec(script + fmt.Sprintf("PRAGMA user_version = %d", o.Version)); err != nil {
		t.Fatalf("write %v: %v", o, err)
	}
	fill(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

// OpenFile opens a database file as it is, and closes it at the end of the
// test.
func OpenFile(t testing.TB, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// fill puts a row in every table but those that triggers keep.
func fill(t testing.TB, db *sql.DB) {
	t.Helper()
	for _, table := range names(t, db, `SELECT name FROM sqlite_master WHERE type = 'table' AND name <> 'chat_counts' ORDER BY name`) {
		var values []string
		for i, c := range names(t, db, `SELECT name || ' ' || type FROM pragma_table_info(?) ORDER BY cid`, table) {
			if name, ok := strings.CutSuffix(c, " TEXT"); ok {
				values = append(values, "'"+name+" of "+table+"'")
			} else {
				values = append(values, fmt.Sprint(i+1))
			}
		}
		if _, err := db.Exec(`INSERT INTO ` + table + ` VALUES (` + strings.Join(values, ", ") + `)`); err != nil {
			t.Fatalf("fill %s: %v", table, err)
		}
	}
}

// Contents is every value in the database as "table.column = value", sorted.
func Contents(t testing.TB, db *sql.DB) []string {
	t.Helper()
	var out []string
	for _, table := range names(t, db, `SELECT name FROM sqlite_master WHERE type = 'table'`) {
		var each []string
		for _, c := range names(t, db, `SELECT name FROM pragma_table_info(?)`, table) {
			each = append(each, `'`+table+`.`+c+` = ' || `+c)
		}
		for _, row := range names(t, db, `SELECT `+strings.Join(each, ` || char(10) || `)+` FROM `+table) {
			out = append(out, strings.Split(row, "\n")...)
		}
	}
	slices.Sort(out)
	return out
}

// Shape describes the tables, columns, indexes and triggers of a database,
// one per line, sorted. It asks SQLite what they mean and leaves out how they
// were written, so a table that was altered can equal one made at once. The
// order of columns counts. Triggers, and the conditions of partial indexes,
// are compared as text: SQLite describes them no other way.
func Shape(t testing.TB, db *sql.DB) []string {
	t.Helper()
	var out []string
	for _, query := range []string{
		`SELECT 'table ' || l.name || ': without rowid ' || l.wr || ', strict ' || l.strict
		   FROM pragma_table_list l WHERE l.schema = 'main' AND l.name NOT LIKE 'sqlite_%'`,
		`SELECT 'column ' || m.name || '.' || c.name || ': ' || c.cid || ' ' || c.type || ', not null ' || c."notnull" ||
		        ', default ' || ifnull(c.dflt_value, 'none') || ', key ' || c.pk || ', hidden ' || c.hidden
		   FROM sqlite_master m, pragma_table_xinfo(m.name) c WHERE m.type = 'table'`,
		`SELECT 'index ' || m.name || '.' || l.name || ': unique ' || l."unique" || ', from ' || l.origin || ', partial ' || l.partial ||
		        ', on ' || (SELECT group_concat(ifnull(x.name, x.cid) || ' ' || x."desc" || ' ' || x.coll || ' ' || x.key, ', ')
		                      FROM (SELECT * FROM pragma_index_xinfo(l.name) ORDER BY seqno) x)
		   FROM sqlite_master m, pragma_index_list(m.name) l WHERE m.type = 'table'`,
		`SELECT 'reference ' || m.name || '.' || f."from" || ': ' || f."table" || '.' || ifnull(f."to", 'key') || ', ' || f.on_update || ', ' || f.on_delete
		   FROM sqlite_master m, pragma_foreign_key_list(m.name) f WHERE m.type = 'table'`,
		`SELECT 'condition ' || name || ': ' || substr(sql, instr(upper(sql), ' WHERE ')) FROM sqlite_master
		  WHERE type = 'index' AND instr(upper(sql), ' WHERE ') > 0`,
		`SELECT 'trigger ' || name || ': ' || sql FROM sqlite_master WHERE type = 'trigger'`,
	} {
		for _, line := range names(t, db, query) {
			out = append(out, strings.ReplaceAll(strings.Join(strings.Fields(line), " "), " = ", "="))
		}
	}
	slices.Sort(out)
	return out
}

// Missing are the lines of want that have does not have.
func Missing(have, want []string) []string {
	in := map[string]bool{}
	for _, line := range have {
		in[line] = true
	}
	var out []string
	for _, line := range want {
		if !in[line] {
			out = append(out, line)
		}
	}
	return out
}

// names are the rows of a query with one column of text.
func names(t testing.TB, db *sql.DB, query string, args ...any) []string {
	t.Helper()
	rows, err := db.Query(query, args...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// Crash makes the closed database at path look as a process that died left
// it: statement is committed, but only in the log beside the file.
func Crash(t testing.TB, path, statement string) {
	t.Helper()
	db := OpenFile(t, path)
	if _, err := db.Exec(`PRAGMA journal_mode = WAL; ` + statement); err != nil {
		t.Fatal(err)
	}
	left := map[string][]byte{}
	for _, name := range []string{path, path + "-wal"} {
		raw, err := os.ReadFile(name)
		if err != nil || len(raw) == 0 {
			t.Fatalf("%s: %d bytes, %v", name, len(raw), err)
		}
		left[name] = raw
	}
	if err := db.Close(); err != nil { // which folds the log into the file
		t.Fatal(err)
	}
	for name, raw := range left {
		if err := os.WriteFile(name, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
