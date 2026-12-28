package queue

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite"
)

type State string

const (
	Queued    State = "queued"
	Claimed   State = "claimed"
	Blocked   State = "blocked"
	Done      State = "done"
	Failed    State = "failed"
	Cancelled State = "cancelled"
)

type Entry struct {
	ID          int64     `json:"id"`
	Repo        string    `json:"repo"`
	RunID       string    `json:"run_id"`
	Branch      string    `json:"branch,omitempty"`
	Priority    int       `json:"priority"`
	State       State     `json:"state"`
	Position    int       `json:"position,omitempty"`
	Owner       string    `json:"-"`
	LeaseUntil  time.Time `json:"lease_until,omitempty"`
	HeartbeatAt time.Time `json:"heartbeat_at,omitempty"`
	LastError   string    `json:"last_error,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type Store struct{ db *sql.DB }

type Limits struct{ Global, Repo, Branch int }

func DefaultLimits() Limits { return Limits{Global: 4, Repo: 1, Branch: 1} }

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open queue database: %w", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA foreign_keys = ON; PRAGMA busy_timeout = 5000; PRAGMA journal_mode = WAL;
CREATE TABLE IF NOT EXISTS queue_entries (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 repo TEXT NOT NULL,
 run_id TEXT NOT NULL,
 branch TEXT NOT NULL DEFAULT '',
 priority INTEGER NOT NULL DEFAULT 0,
 state TEXT NOT NULL,
 owner TEXT NOT NULL DEFAULT '',
 lease_until TEXT NOT NULL DEFAULT '',
 heartbeat_at TEXT NOT NULL DEFAULT '',
 last_error TEXT NOT NULL DEFAULT '',
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL,
 UNIQUE(repo, run_id)
);
CREATE INDEX IF NOT EXISTS idx_queue_claim ON queue_entries(state, priority DESC, id ASC);
CREATE TABLE IF NOT EXISTS queue_settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS queue_dependencies (
 entry_id INTEGER NOT NULL REFERENCES queue_entries(id) ON DELETE CASCADE,
 depends_on INTEGER NOT NULL REFERENCES queue_entries(id) ON DELETE CASCADE,
 PRIMARY KEY(entry_id, depends_on),
 CHECK(entry_id <> depends_on)
);
INSERT OR IGNORE INTO queue_settings(key,value) VALUES ('paused','false');`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate queue database: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) Enqueue(repo, runID, branch string, priority int) (Entry, bool, error) {
	now := time.Now().UTC()
	res, err := s.db.Exec(`INSERT OR IGNORE INTO queue_entries(repo,run_id,branch,priority,state,created_at,updated_at) VALUES(?,?,?,?,?,?,?)`, repo, runID, branch, priority, string(Queued), stamp(now), stamp(now))
	if err != nil {
		return Entry{}, false, fmt.Errorf("enqueue run: %w", err)
	}
	id, _ := res.LastInsertId()
	created, _ := res.RowsAffected()
	if created == 0 {
		var state State
		if err := s.db.QueryRow(`SELECT state FROM queue_entries WHERE repo=? AND run_id=?`, repo, runID).Scan(&state); err != nil {
			return Entry{}, false, err
		}
		if state == Blocked || state == Failed || state == Cancelled {
			_, err = s.db.Exec(`UPDATE queue_entries SET state=?,priority=?,branch=?,last_error='',updated_at=? WHERE repo=? AND run_id=?`, string(Queued), priority, branch, stamp(now), repo, runID)
			if err != nil {
				return Entry{}, false, fmt.Errorf("requeue run: %w", err)
			}
		}
		id = 0
		if err := s.db.QueryRow(`SELECT id FROM queue_entries WHERE repo=? AND run_id=?`, repo, runID).Scan(&id); err != nil {
			return Entry{}, false, err
		}
	}
	e, err := s.Get(id)
	return e, created == 1, err
}

func (s *Store) Get(id int64) (Entry, error) {
	var e Entry
	var state, until, beat, created, updated string
	err := s.db.QueryRow(`SELECT id,repo,run_id,branch,priority,state,owner,lease_until,heartbeat_at,last_error,created_at,updated_at FROM queue_entries WHERE id=?`, id).Scan(&e.ID, &e.Repo, &e.RunID, &e.Branch, &e.Priority, &state, &e.Owner, &until, &beat, &e.LastError, &created, &updated)
	if err != nil {
		return Entry{}, err
	}
	e.State = State(state)
	e.LeaseUntil = parseTime(until)
	e.HeartbeatAt = parseTime(beat)
	e.CreatedAt = parseTime(created)
	e.UpdatedAt = parseTime(updated)
	return e, nil
}

func (s *Store) GetByRun(repo, runID string) (Entry, error) {
	var id int64
	if err := s.db.QueryRow(`SELECT id FROM queue_entries WHERE repo=? AND run_id=?`, repo, runID).Scan(&id); err != nil {
		return Entry{}, err
	}
	return s.Get(id)
}

func (s *Store) List() ([]Entry, error) {
	rows, err := s.db.Query(`SELECT id,repo,run_id,branch,priority,state,owner,lease_until,heartbeat_at,last_error,created_at,updated_at FROM queue_entries ORDER BY CASE state WHEN 'queued' THEN 0 WHEN 'claimed' THEN 1 WHEN 'blocked' THEN 2 ELSE 3 END, priority DESC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Entry
	for rows.Next() {
		var e Entry
		var state, until, beat, created, updated string
		if err := rows.Scan(&e.ID, &e.Repo, &e.RunID, &e.Branch, &e.Priority, &state, &e.Owner, &until, &beat, &e.LastError, &created, &updated); err != nil {
			return nil, err
		}
		e.State = State(state)
		e.LeaseUntil = parseTime(until)
		e.HeartbeatAt = parseTime(beat)
		e.CreatedAt = parseTime(created)
		e.UpdatedAt = parseTime(updated)
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	position := 0
	for i := range out {
		if out[i].State == Queued {
			position++
			out[i].Position = position
		}
	}
	return out, nil
}

func (s *Store) Claim(owner string, now time.Time, lease time.Duration, globalLimit, repoLimit, branchLimit int) (Entry, bool, error) {
	if globalLimit < 1 {
		globalLimit = 1
	}
	if repoLimit < 1 {
		repoLimit = 1
	}
	if branchLimit < 1 {
		branchLimit = 1
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Entry{}, false, err
	}
	defer tx.Rollback()
	var paused string
	if err := tx.QueryRow(`SELECT value FROM queue_settings WHERE key='paused'`).Scan(&paused); err != nil {
		return Entry{}, false, err
	}
	if paused == "true" {
		return Entry{}, false, nil
	}
	cutoff := stamp(now.UTC())
	// Expired leases return to the queue. A reclaimed run is driven through the
	// normal pipeline path, whose persisted delivery evidence prevents duplicate publication.
	if _, err := tx.Exec(`UPDATE queue_entries SET state=?,owner='',lease_until='',last_error='execution lease expired; recovered after restart',updated_at=? WHERE state=? AND lease_until<=?`, string(Queued), cutoff, string(Claimed), cutoff); err != nil {
		return Entry{}, false, err
	}
	if _, err := tx.Exec(`UPDATE queue_entries SET state=?,last_error='dependency did not complete successfully',updated_at=? WHERE state=? AND EXISTS (SELECT 1 FROM queue_dependencies d JOIN queue_entries dep ON dep.id=d.depends_on WHERE d.entry_id=queue_entries.id AND dep.state IN ('failed','cancelled'))`, string(Failed), cutoff, string(Queued)); err != nil {
		return Entry{}, false, err
	}
	var active int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM queue_entries WHERE state=? AND lease_until>?`, string(Claimed), cutoff).Scan(&active); err != nil {
		return Entry{}, false, err
	}
	if active >= globalLimit {
		return Entry{}, false, nil
	}
	rows, err := tx.Query(`SELECT id,repo,run_id,branch,priority,last_error FROM queue_entries q WHERE state=? AND (SELECT COUNT(*) FROM queue_entries a WHERE a.state=? AND a.lease_until>? AND a.repo=q.repo) < ? AND (q.branch='' OR (SELECT COUNT(*) FROM queue_entries a WHERE a.state=? AND a.lease_until>? AND a.repo=q.repo AND a.branch=q.branch) < ?) AND NOT EXISTS (SELECT 1 FROM queue_dependencies d JOIN queue_entries dep ON dep.id=d.depends_on WHERE d.entry_id=q.id AND dep.state<>'done') ORDER BY priority DESC,id ASC`, string(Queued), string(Claimed), cutoff, repoLimit, string(Claimed), cutoff, branchLimit)
	if err != nil {
		return Entry{}, false, err
	}
	var e Entry
	if rows.Next() {
		err = rows.Scan(&e.ID, &e.Repo, &e.RunID, &e.Branch, &e.Priority, &e.LastError)
	} else {
		err = rows.Err()
	}
	_ = rows.Close()
	if err != nil {
		return Entry{}, false, err
	}
	if e.ID == 0 {
		return Entry{}, false, nil
	}
	until := now.UTC().Add(lease)
	res, err := tx.Exec(`UPDATE queue_entries SET state=?,owner=?,lease_until=?,heartbeat_at=?,updated_at=? WHERE id=? AND state=?`, string(Claimed), owner, stamp(until), cutoff, cutoff, e.ID, string(Queued))
	if err != nil {
		return Entry{}, false, err
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return Entry{}, false, nil
	}
	if err := tx.Commit(); err != nil {
		return Entry{}, false, err
	}
	e.State = Claimed
	e.Owner = owner
	e.LeaseUntil = until
	e.HeartbeatAt = now.UTC()
	return e, true, nil
}

func (s *Store) Heartbeat(id int64, owner string, now time.Time, lease time.Duration) error {
	res, err := s.db.Exec(`UPDATE queue_entries SET heartbeat_at=?,lease_until=?,updated_at=? WHERE id=? AND state=? AND owner=?`, stamp(now.UTC()), stamp(now.UTC().Add(lease)), stamp(now.UTC()), id, string(Claimed), owner)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return errors.New("queue lease was lost")
	}
	return nil
}

func (s *Store) Finish(id int64, owner string, state State, cause error) error {
	if state != Blocked && state != Done && state != Failed && state != Cancelled {
		return fmt.Errorf("invalid finished queue state %q", state)
	}
	reason := ""
	if cause != nil {
		reason = cause.Error()
	}
	res, err := s.db.Exec(`UPDATE queue_entries SET state=?,owner='',lease_until='',last_error=?,updated_at=? WHERE id=? AND state=? AND owner=?`, string(state), reason, stamp(time.Now().UTC()), id, string(Claimed), owner)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return errors.New("queue lease was lost")
	}
	return nil
}

func (s *Store) SetPaused(paused bool) error {
	v := "false"
	if paused {
		v = "true"
	}
	_, err := s.db.Exec(`UPDATE queue_settings SET value=? WHERE key='paused'`, v)
	return err
}

func (s *Store) Cancel(id int64) error {
	res, err := s.db.Exec(`UPDATE queue_entries SET state=?,owner='',lease_until='',updated_at=? WHERE id=? AND state=?`, string(Cancelled), stamp(time.Now().UTC()), id, string(Queued))
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return errors.New("only queued entries can be cancelled")
	}
	return nil
}

func (s *Store) AddDependency(entryID, dependsOnID int64) error {
	if entryID == dependsOnID {
		return errors.New("queue entry cannot depend on itself")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var state State
	if err := tx.QueryRow(`SELECT state FROM queue_entries WHERE id=?`, entryID).Scan(&state); err != nil {
		return err
	}
	if state != Queued {
		return errors.New("dependencies can only be added to queued entries")
	}
	var exists int
	if err := tx.QueryRow(`SELECT 1 FROM queue_entries WHERE id=?`, dependsOnID).Scan(&exists); err != nil {
		return fmt.Errorf("dependency entry %d: %w", dependsOnID, err)
	}
	var cycle int
	if err := tx.QueryRow(`WITH RECURSIVE descendants(id) AS (SELECT depends_on FROM queue_dependencies WHERE entry_id=? UNION SELECT d.depends_on FROM queue_dependencies d JOIN descendants x ON d.entry_id=x.id) SELECT EXISTS(SELECT 1 FROM descendants WHERE id=?)`, dependsOnID, entryID).Scan(&cycle); err != nil {
		return err
	}
	if cycle != 0 {
		return errors.New("queue dependency would create a cycle")
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO queue_dependencies(entry_id,depends_on) VALUES(?,?)`, entryID, dependsOnID); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) Paused() (bool, error) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM queue_settings WHERE key='paused'`).Scan(&v)
	return v == "true", err
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
func parseTime(v string) time.Time {
	if v == "" {
		return time.Time{}
	}
	t, _ := time.Parse(time.RFC3339Nano, v)
	return t
}
