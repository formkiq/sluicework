package spot

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite"
)

type SQLiteStore struct {
	db      *sql.DB
	backend string
}

func OpenSQLite(path, backend string) (*SQLiteStore, error) {
	if !namePattern.MatchString(backend) {
		return nil, errors.New("invalid Spot backend")
	}
	db, e := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if e != nil {
		return nil, e
	}
	db.SetMaxOpenConns(1)
	if _, e = db.Exec(`CREATE TABLE IF NOT EXISTS spot_fleets(backend TEXT PRIMARY KEY, version INTEGER NOT NULL, body TEXT NOT NULL)`); e != nil {
		db.Close()
		return nil, e
	}
	return &SQLiteStore{db, backend}, nil
}
func (s *SQLiteStore) Close() error { return s.db.Close() }

// SQLite's busy handler can outlast ExecContext cancellation while sleeping on
// a lock. Apply the remaining operation budget to that handler itself. Hold the
// same connection through the query/write; each operation resets its own timeout
// so a short diagnostic budget cannot leak into a later lifecycle operation.
func (s *SQLiteStore) connection(ctx context.Context) (*sql.Conn, error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	timeout := 5000
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			conn.Close()
			return nil, context.DeadlineExceeded
		}
		if milliseconds := int(remaining / time.Millisecond); milliseconds < timeout {
			timeout = milliseconds
		}
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA busy_timeout = %d", timeout)); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func (s *SQLiteStore) Load(ctx context.Context) (State, error) {
	state := State{Allocations: map[string]Allocation{}}
	conn, err := s.connection(ctx)
	if err != nil {
		return state, err
	}
	defer conn.Close()
	var body string
	var version int64
	e := conn.QueryRowContext(ctx, "SELECT version,body FROM spot_fleets WHERE backend=?", s.backend).Scan(&version, &body)
	if errors.Is(e, sql.ErrNoRows) {
		return state, nil
	}
	if e != nil {
		return state, e
	}
	if len(body) > 300000 || json.Unmarshal([]byte(body), &state) != nil || state.Version != version {
		return State{}, errors.New("invalid persisted Spot fleet")
	}
	return state, nil
}
func (s *SQLiteStore) Save(ctx context.Context, state *State) error {
	next := cloneState(*state)
	next.Version++
	body, e := json.Marshal(next)
	if e != nil {
		return e
	}
	if len(body) > 300000 {
		return errors.New("Spot fleet exceeds its storage limit")
	}
	conn, e := s.connection(ctx)
	if e != nil {
		return e
	}
	defer conn.Close()
	var r sql.Result
	if state.Version == 0 {
		r, e = conn.ExecContext(ctx, "INSERT INTO spot_fleets(backend,version,body) VALUES(?,?,?) ON CONFLICT(backend) DO NOTHING", s.backend, next.Version, string(body))
	} else {
		r, e = conn.ExecContext(ctx, "UPDATE spot_fleets SET version=?,body=? WHERE backend=? AND version=?", next.Version, string(body), s.backend, state.Version)
	}
	if e != nil {
		return e
	}
	n, e := r.RowsAffected()
	if e != nil {
		return e
	}
	if n != 1 {
		return ErrConflict
	}
	state.Version = next.Version
	return nil
}
