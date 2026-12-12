package publication

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Save is compare-and-swap. Reservations, desired state and the coverage ledger
// commit together. Neither snapshots nor confirmed occurrences have a queue TTL.
type Store interface {
	Get(context.Context, string) (State, error)
	Save(context.Context, *State) error
	List(context.Context) ([]Summary, error)
}

const maxStateBytes = 12 << 20

type SQLiteStore struct{ DB *sql.DB }

func NewSQLite(db *sql.DB) (*SQLiteStore, error) {
	_, e := db.Exec(`CREATE TABLE IF NOT EXISTS publication_targets (id TEXT PRIMARY KEY,revision INTEGER NOT NULL,body TEXT NOT NULL,summary TEXT NOT NULL);`)
	return &SQLiteStore{DB: db}, e
}
func (s *SQLiteStore) Get(ctx context.Context, key string) (State, error) {
	var out State
	var raw []byte
	e := s.DB.QueryRowContext(ctx, "SELECT body FROM publication_targets WHERE id=?", key).Scan(&raw)
	if errors.Is(e, sql.ErrNoRows) {
		return out, ErrNotFound
	}
	if e == nil {
		e = json.Unmarshal(raw, &out)
	}
	return out, e
}
func (s *SQLiteStore) Save(ctx context.Context, v *State) error {
	next := *v
	next.Revision++
	raw, e := json.Marshal(next)
	if e != nil {
		return e
	}
	if len(raw) > maxStateBytes {
		return errors.New("publication history requires archival before further admissions")
	}
	summary, e := json.Marshal(next.Summary())
	if e != nil {
		return e
	}
	var result sql.Result
	if v.Revision == 0 {
		result, e = s.DB.ExecContext(ctx, "INSERT INTO publication_targets(id,revision,body,summary) VALUES(?,?,?,?) ON CONFLICT(id) DO NOTHING", v.Target.Key(), next.Revision, string(raw), string(summary))
	} else {
		result, e = s.DB.ExecContext(ctx, "UPDATE publication_targets SET revision=?,body=?,summary=? WHERE id=? AND revision=?", next.Revision, string(raw), string(summary), v.Target.Key(), v.Revision)
	}
	if e != nil {
		return e
	}
	n, e := result.RowsAffected()
	if e != nil {
		return e
	}
	if n != 1 {
		return ErrConflict
	}
	v.Revision = next.Revision
	return nil
}
func (s *SQLiteStore) List(ctx context.Context) ([]Summary, error) {
	rows, e := s.DB.QueryContext(ctx, "SELECT summary FROM publication_targets ORDER BY id LIMIT 129")
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Summary{}
	for rows.Next() {
		var raw []byte
		var v Summary
		if e = rows.Scan(&raw); e != nil {
			return nil, e
		}
		if e = json.Unmarshal(raw, &v); e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	if len(out) > 128 {
		return nil, errors.New("publication target limit exceeded")
	}
	return out, rows.Err()
}

type Backup struct {
	Version   int       `json:"version"`
	Owner     string    `json:"owner"`
	CreatedAt time.Time `json:"createdAt"`
	Targets   []State   `json:"targets"`
}

func Export(ctx context.Context, store Store, owner string, now time.Time) (Backup, error) {
	result := Backup{Version: 1, Owner: owner, CreatedAt: now, Targets: []State{}}
	all, e := store.List(ctx)
	if e != nil {
		return result, e
	}
	for _, row := range all {
		if row.Target.Owner != owner {
			continue
		}
		v, e := store.Get(ctx, row.Target.Key())
		if e != nil {
			return result, e
		}
		result.Targets = append(result.Targets, v)
	}
	return result, nil
}

// Restore never revives execution authority. An operator must reconcile the
// actual live inventory and outstanding publications before enabling a target.
func Restore(ctx context.Context, store Store, backup Backup, owner string) error {
	if backup.Version != 1 || backup.Owner != owner || !name.MatchString(owner) || len(backup.Targets) > 128 {
		return ErrInvalid
	}
	for _, v := range backup.Targets {
		if v.Target.Validate() != nil || v.Target.Owner != owner {
			return ErrInvalid
		}
		if v.Snapshot != nil {
			m, e := ParseManifest(v.Snapshot.Raw, v.Target)
			if e != nil || Hash(v.Snapshot.Raw) != v.Snapshot.Digest || string(rawManifest(m)) != string(rawManifest(v.Snapshot.Manifest)) {
				return ErrInvalid
			}
		}
		if v.Active != nil && (len(v.Active.Attempts) < 1 || len(v.Active.Attempts) > 32 || len(v.Active.Occurrences) > MaxEntries) {
			return ErrInvalid
		}
		if v.Refresh != nil && !validDispatchIntent(*v.Refresh) {
			return ErrInvalid
		}
		if v.Active != nil {
			for _, intent := range v.Active.Attempts {
				if !validDispatchIntent(intent) {
					return ErrInvalid
				}
			}
		}
		for key, o := range v.Occurrences {
			if !o.Entry.valid() || o.Entry.Key(v.Target) != key {
				return ErrInvalid
			}
		}
		if _, e := store.Get(ctx, v.Target.Key()); !errors.Is(e, ErrNotFound) {
			return ErrConflict
		}
	}
	for _, v := range backup.Targets {
		v.Revision = 0
		v.Target.Enabled = false
		v.RestoreRequired = true
		v.RefreshRequested = false
		v.Status = "reconciliation_required"
		v.Issue = "Restored state requires live inventory and outstanding-run reconciliation"
		v.NextWakeAt = nil
		if e := store.Save(ctx, &v); e != nil {
			return e
		}
	}
	return nil
}
func rawManifest(m Manifest) []byte { v, _ := json.Marshal(m); return v }
