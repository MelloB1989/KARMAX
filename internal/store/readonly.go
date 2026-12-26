package store

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"

	"go.uber.org/zap"
)

// ErrOldSchema is a database that an older KARMAX made and none has brought up
// to date.
var ErrOldSchema = errors.New("this database is from an older KARMAX")

// OpenReadOnly opens an existing SQLite database for reading. SQLite itself
// refuses every write through it, and no migration is applied: a schema that
// lacks something is ErrOldSchema.
func OpenReadOnly(dsn string, log *zap.Logger) (*Store, error) {
	target, err := ParseDSN(dsn)
	if err != nil {
		return nil, err
	}
	if target.Kind != SQLite {
		return nil, fmt.Errorf("only an SQLite database can be opened read only, not %s", target.Kind)
	}
	path, _, _ := strings.Cut(strings.TrimPrefix(target.Conn, "file:"), "?")
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	d, err := dialectFor(SQLite)
	if err != nil {
		return nil, err
	}
	open := func(more string) (*Store, error) {
		db, err := sql.Open(target.Driver, "file:"+(&url.URL{Path: path}).EscapedPath()+"?mode=ro&_query_only=1&_busy_timeout=5000"+more)
		if err != nil {
			return nil, err
		}
		s := &Store{db: db, d: d, log: log, readOnly: true}
		s.mu.on = d.SerializeWrites()
		if err := s.lacks(target.Driver); err != nil {
			db.Close()
			return nil, err
		}
		return s, nil
	}
	s, err := open("")
	if err == nil || errors.Is(err, ErrOldSchema) {
		return s, err
	}
	// In WAL mode a reader needs a file beside the database, which it cannot
	// make in a directory it may not write to. With no log there, nobody has
	// the database open and it can be read as it lies.
	if _, werr := os.Stat(path + "-wal"); !errors.Is(werr, os.ErrNotExist) {
		return nil, fmt.Errorf("open %s read only: %w", path, err)
	}
	if s, err = open("&immutable=1"); err != nil && !errors.Is(err, ErrOldSchema) {
		return nil, fmt.Errorf("open %s read only: %w", path, err)
	}
	return s, err
}

// lacks compares the database with one made now, in memory.
func (s *Store) lacks(driver string) error {
	have, err := columnsOf(s.db)
	if err != nil {
		return err
	}
	db, err := sql.Open(driver, ":memory:")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1) // each connection would be a database of its own
	fresh := &Store{db: db, d: s.d, log: zap.NewNop()}
	if err := fresh.migrate(); err != nil {
		return err
	}
	want, err := columnsOf(db)
	if err != nil {
		return err
	}
	var missing []string
	for c := range want {
		if !have[c] {
			missing = append(missing, c)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	slices.Sort(missing)
	return fmt.Errorf("%w: it lacks %s (%d columns in all). It was not changed. Start this KARMAX on it once, which brings it up to date, or look with the version that made it",
		ErrOldSchema, missing[0], len(missing))
}

// columnsOf are the columns of every table, as table.column.
func columnsOf(db *sql.DB) (map[string]bool, error) {
	rows, err := db.Query(`SELECT m.name || '.' || c.name FROM sqlite_master m, pragma_table_info(m.name) c WHERE m.type = 'table'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		out[c] = true
	}
	return out, rows.Err()
}
