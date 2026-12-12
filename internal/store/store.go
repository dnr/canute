// Package store persists canute state in SQLite.
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/dnr/canute/internal/model"
	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS items (
  key TEXT PRIMARY KEY,
  repo TEXT NOT NULL,
  number INTEGER NOT NULL,
  kind TEXT NOT NULL,
  state TEXT NOT NULL,
  updated_at INTEGER NOT NULL,
  fetched_at INTEGER NOT NULL,
  data BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS sources (
  key TEXT NOT NULL,
  source TEXT NOT NULL,
  detail TEXT NOT NULL DEFAULT '',
  at INTEGER NOT NULL,
  PRIMARY KEY (key, source)
);
CREATE TABLE IF NOT EXISTS notifs (
  thread_id TEXT PRIMARY KEY,
  key TEXT NOT NULL,
  reason TEXT NOT NULL,
  unread INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS notifs_key ON notifs(key);
CREATE TABLE IF NOT EXISTS user_state (
  key TEXT PRIMARY KEY,
  seen_at INTEGER NOT NULL DEFAULT 0,
  done_at INTEGER NOT NULL DEFAULT 0,
  muted_at INTEGER NOT NULL DEFAULT 0,
  snooze_until INTEGER NOT NULL DEFAULT 0,
  note TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS people (
  login TEXT PRIMARY KEY,
  name TEXT NOT NULL DEFAULT '',
  member INTEGER NOT NULL DEFAULT 0,
  fetched_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS kv (
  k TEXT PRIMARY KEY,
  v TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS fam (
  repo TEXT NOT NULL,
  path TEXT NOT NULL,
  weight REAL NOT NULL,
  PRIMARY KEY (repo, path)
);
CREATE TABLE IF NOT EXISTS actions (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  key TEXT NOT NULL,
  action TEXT NOT NULL,
  at INTEGER NOT NULL
);
`

type Store struct {
	db *sql.DB
}

func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("init schema: %w", err)
	}
	st := &Store{db: db}
	if err := st.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return st, nil
}

func (s *Store) Close() error { return s.db.Close() }

// addColumns are columns added after the initial schema.
var addColumns = []struct{ table, column, def string }{
	{"user_state", "flagged_at", "INTEGER NOT NULL DEFAULT 0"},
	{"user_state", "involved_at", "INTEGER NOT NULL DEFAULT 0"},
}

func (s *Store) migrate() error {
	for _, c := range addColumns {
		var n int
		err := s.db.QueryRow(`SELECT count(*) FROM pragma_table_info(?) WHERE name = ?`, c.table, c.column).Scan(&n)
		if err != nil {
			return err
		}
		if n == 0 {
			if _, err := s.db.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", c.table, c.column, c.def)); err != nil {
				return err
			}
		}
	}
	return nil
}

func ts(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func fromTS(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.UnixMilli(v)
}

// PutItem stores a hydrated item.
func (s *Store) PutItem(it *model.Item, fetchedAt time.Time) error {
	data, err := json.Marshal(it)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO items (key, repo, number, kind, state, updated_at, fetched_at, data)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET repo=excluded.repo, number=excluded.number, kind=excluded.kind,
		  state=excluded.state, updated_at=excluded.updated_at, fetched_at=excluded.fetched_at, data=excluded.data`,
		it.Key, it.Repo, it.Number, it.Kind, it.State, ts(it.UpdatedAt), ts(fetchedAt), data)
	return err
}

func (s *Store) GetItem(key model.Key) (*model.Item, error) {
	var data []byte
	err := s.db.QueryRow(`SELECT data FROM items WHERE key = ?`, key).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var it model.Item
	return &it, json.Unmarshal(data, &it)
}

// ItemUpdatedAt returns stored updated_at for keys (missing keys absent).
func (s *Store) ItemUpdatedAt() (map[model.Key]time.Time, error) {
	rows, err := s.db.Query(`SELECT key, updated_at FROM items`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[model.Key]time.Time{}
	for rows.Next() {
		var k string
		var u int64
		if err := rows.Scan(&k, &u); err != nil {
			return nil, err
		}
		out[model.Key(k)] = fromTS(u)
	}
	return out, rows.Err()
}

// Items loads all items updated at or after since.
func (s *Store) Items(since time.Time) ([]*model.Item, error) {
	rows, err := s.db.Query(`SELECT data FROM items WHERE updated_at >= ? ORDER BY updated_at DESC`, ts(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.Item
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var it model.Item
		if err := json.Unmarshal(data, &it); err != nil {
			return nil, err
		}
		out = append(out, &it)
	}
	return out, rows.Err()
}

// AddSource records how an item was discovered (e.g. "poll", "search", "notif").
func (s *Store) AddSource(key model.Key, source, detail string, at time.Time) error {
	_, err := s.db.Exec(`INSERT INTO sources (key, source, detail, at) VALUES (?, ?, ?, ?)
		ON CONFLICT(key, source) DO UPDATE SET detail=excluded.detail, at=excluded.at`,
		key, source, detail, ts(at))
	return err
}

type Source struct {
	Source string
	Detail string
	At     time.Time
}

func (s *Store) Sources() (map[model.Key][]Source, error) {
	rows, err := s.db.Query(`SELECT key, source, detail, at FROM sources`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[model.Key][]Source{}
	for rows.Next() {
		var k, src, det string
		var at int64
		if err := rows.Scan(&k, &src, &det, &at); err != nil {
			return nil, err
		}
		out[model.Key(k)] = append(out[model.Key(k)], Source{src, det, fromTS(at)})
	}
	return out, rows.Err()
}

type Notif struct {
	ThreadID  string
	Key       model.Key
	Reason    string
	Unread    bool
	UpdatedAt time.Time
}

func (s *Store) PutNotif(n Notif) error {
	_, err := s.db.Exec(`INSERT INTO notifs (thread_id, key, reason, unread, updated_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(thread_id) DO UPDATE SET key=excluded.key, reason=excluded.reason, unread=excluded.unread,
		  updated_at=excluded.updated_at`,
		n.ThreadID, n.Key, n.Reason, n.Unread, ts(n.UpdatedAt))
	return err
}

func (s *Store) Notifs() (map[model.Key][]Notif, error) {
	rows, err := s.db.Query(`SELECT thread_id, key, reason, unread, updated_at FROM notifs`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[model.Key][]Notif{}
	for rows.Next() {
		var n Notif
		var at int64
		if err := rows.Scan(&n.ThreadID, &n.Key, &n.Reason, &n.Unread, &at); err != nil {
			return nil, err
		}
		n.UpdatedAt = fromTS(at)
		out[n.Key] = append(out[n.Key], n)
	}
	return out, rows.Err()
}

// UserState is your local disposition of an item.
type UserState struct {
	SeenAt      time.Time // you looked at it (detail view)
	DoneAt      time.Time // dismissed until new activity
	MutedAt     time.Time // hidden except direct mentions/review requests
	SnoozeUntil time.Time // hidden until this time
	FlaggedAt   time.Time // manually flagged: shows as an action
	InvolvedAt  time.Time // manually promoted to involved
	Note        string
}

func (s *Store) UserStates() (map[model.Key]UserState, error) {
	rows, err := s.db.Query(`SELECT key, ` + userStateCols + ` FROM user_state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[model.Key]UserState{}
	for rows.Next() {
		var k string
		us, err := scanUserState(rows, &k)
		if err != nil {
			return nil, err
		}
		out[model.Key(k)] = us
	}
	return out, rows.Err()
}

const userStateCols = `seen_at, done_at, muted_at, snooze_until, flagged_at, involved_at, note`

func scanUserState(r interface{ Scan(...any) error }, key *string) (UserState, error) {
	var a, b, c, d, e, f int64
	var us UserState
	if err := r.Scan(key, &a, &b, &c, &d, &e, &f, &us.Note); err != nil {
		return us, err
	}
	us.SeenAt, us.DoneAt, us.MutedAt, us.SnoozeUntil = fromTS(a), fromTS(b), fromTS(c), fromTS(d)
	us.FlaggedAt, us.InvolvedAt = fromTS(e), fromTS(f)
	return us, nil
}

// GetUserState returns one item's state (zero value if none).
func (s *Store) GetUserState(key model.Key) (UserState, error) {
	var k string
	us, err := scanUserState(s.db.QueryRow(`SELECT key, `+userStateCols+` FROM user_state WHERE key = ?`, key), &k)
	if errors.Is(err, sql.ErrNoRows) {
		return UserState{}, nil
	}
	return us, err
}

func (s *Store) PutUserState(key model.Key, us UserState) error {
	_, err := s.db.Exec(`INSERT INTO user_state (key, `+userStateCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET seen_at=excluded.seen_at, done_at=excluded.done_at, muted_at=excluded.muted_at,
		  snooze_until=excluded.snooze_until, flagged_at=excluded.flagged_at, involved_at=excluded.involved_at,
		  note=excluded.note`,
		key, ts(us.SeenAt), ts(us.DoneAt), ts(us.MutedAt), ts(us.SnoozeUntil), ts(us.FlaggedAt), ts(us.InvolvedAt), us.Note)
	return err
}

// PutUserStates writes many states (and logs action for each) in one
// transaction.
func (s *Store) PutUserStates(states map[model.Key]UserState, action string, at time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for k, us := range states {
		if _, err := tx.Exec(`INSERT INTO user_state (key, `+userStateCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(key) DO UPDATE SET seen_at=excluded.seen_at, done_at=excluded.done_at, muted_at=excluded.muted_at,
			  snooze_until=excluded.snooze_until, flagged_at=excluded.flagged_at, involved_at=excluded.involved_at,
			  note=excluded.note`,
			k, ts(us.SeenAt), ts(us.DoneAt), ts(us.MutedAt), ts(us.SnoozeUntil), ts(us.FlaggedAt), ts(us.InvolvedAt), us.Note); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO actions (key, action, at) VALUES (?, ?, ?)`, k, action, ts(at)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// LogAction records a user action (for learning / rule suggestions later).
func (s *Store) LogAction(key model.Key, action string, at time.Time) error {
	_, err := s.db.Exec(`INSERT INTO actions (key, action, at) VALUES (?, ?, ?)`, key, action, ts(at))
	return err
}

type ActionLog struct {
	Key    model.Key
	Action string
	At     time.Time
}

func (s *Store) Actions() ([]ActionLog, error) {
	rows, err := s.db.Query(`SELECT key, action, at FROM actions ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ActionLog
	for rows.Next() {
		var a ActionLog
		var at int64
		if err := rows.Scan(&a.Key, &a.Action, &at); err != nil {
			return nil, err
		}
		a.At = fromTS(at)
		out = append(out, a)
	}
	return out, rows.Err()
}

type PersonRow struct {
	Login     string
	Name      string
	Member    bool
	FetchedAt time.Time
}

func (s *Store) PutPerson(p PersonRow) error {
	_, err := s.db.Exec(`INSERT INTO people (login, name, member, fetched_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(login) DO UPDATE SET name=excluded.name, member=excluded.member, fetched_at=excluded.fetched_at`,
		p.Login, p.Name, p.Member, ts(p.FetchedAt))
	return err
}

// ClearMembers marks everyone as non-member (before reloading the member list).
func (s *Store) ClearMembers() error {
	_, err := s.db.Exec(`UPDATE people SET member = 0`)
	return err
}

func (s *Store) People() (map[string]PersonRow, error) {
	rows, err := s.db.Query(`SELECT login, name, member, fetched_at FROM people`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]PersonRow{}
	for rows.Next() {
		var p PersonRow
		var at int64
		if err := rows.Scan(&p.Login, &p.Name, &p.Member, &at); err != nil {
			return nil, err
		}
		p.FetchedAt = fromTS(at)
		out[p.Login] = p
	}
	return out, rows.Err()
}

func (s *Store) GetKV(k string) (string, error) {
	var v string
	err := s.db.QueryRow(`SELECT v FROM kv WHERE k = ?`, k).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

func (s *Store) SetKV(k, v string) error {
	_, err := s.db.Exec(`INSERT INTO kv (k, v) VALUES (?, ?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, k, v)
	return err
}

func (s *Store) GetTime(k string) (time.Time, error) {
	v, err := s.GetKV(k)
	if err != nil || v == "" {
		return time.Time{}, err
	}
	return time.Parse(time.RFC3339Nano, v)
}

func (s *Store) SetTime(k string, t time.Time) error {
	return s.SetKV(k, t.UTC().Format(time.RFC3339Nano))
}

// ReplaceFamiliarity replaces familiarity weights for a repo.
func (s *Store) ReplaceFamiliarity(repo string, weights map[string]float64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM fam WHERE repo = ?`, repo); err != nil {
		return err
	}
	stmt, err := tx.Prepare(`INSERT INTO fam (repo, path, weight) VALUES (?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for p, w := range weights {
		if _, err := stmt.Exec(repo, p, w); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Familiarity loads weights: repo -> path -> weight.
func (s *Store) Familiarity() (map[string]map[string]float64, error) {
	rows, err := s.db.Query(`SELECT repo, path, weight FROM fam`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]float64{}
	for rows.Next() {
		var r, p string
		var w float64
		if err := rows.Scan(&r, &p, &w); err != nil {
			return nil, err
		}
		if out[r] == nil {
			out[r] = map[string]float64{}
		}
		out[r][p] = w
	}
	return out, rows.Err()
}
