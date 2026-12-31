// Package store keeps the server's state in SQLite: requests to join, phones,
// their settings and status, events, alerts, admins and updates.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite"
)

// ErrNotFound is returned when a row doesn't exist.
var ErrNotFound = errors.New("not found")

// Store wraps the database.
type Store struct {
	db *sql.DB
}

// migrations[i] takes the database from version i to i+1 (PRAGMA
// user_version). Never edit one that has shipped; append a new one.
var migrations = []string{
	// 1
	`CREATE TABLE enroll_requests (
  request_id   TEXT PRIMARY KEY,
  kind         TEXT NOT NULL,
  identity_id  TEXT NOT NULL,
  csr_pem      TEXT NOT NULL,
  info_json    TEXT NOT NULL DEFAULT '{}',
  state        TEXT NOT NULL,
  chain_pem    TEXT,
  created_at   INTEGER NOT NULL,
  decided_at   INTEGER
);
CREATE TABLE identities (
  id           TEXT PRIMARY KEY,
  kind         TEXT NOT NULL,
  name         TEXT NOT NULL DEFAULT '',
  cert_pem     TEXT NOT NULL,
  not_after    INTEGER NOT NULL,
  revoked      INTEGER NOT NULL DEFAULT 0,
  created_at   INTEGER NOT NULL,
  last_seen    INTEGER
);
CREATE TABLE device_state (
  device_id         TEXT PRIMARY KEY REFERENCES identities(id),
  settings_version  INTEGER NOT NULL DEFAULT 0,
  settings_json     TEXT NOT NULL DEFAULT '{}',
  status_json       TEXT,
  status_at         INTEGER
);
CREATE TABLE events (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  device_id    TEXT NOT NULL,
  ts           INTEGER NOT NULL,
  kind         TEXT NOT NULL,
  severity     TEXT NOT NULL,
  detail_json  TEXT
);
CREATE INDEX events_device_ts ON events(device_id, ts);
CREATE TABLE alerts (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  key          TEXT NOT NULL,
  device_id    TEXT NOT NULL,
  kind         TEXT NOT NULL,
  severity     TEXT NOT NULL,
  text         TEXT NOT NULL,
  raised_at    INTEGER NOT NULL,
  cleared_at   INTEGER
);
CREATE INDEX alerts_active ON alerts(cleared_at, key);
CREATE TABLE kv (
  k TEXT PRIMARY KEY,
  v TEXT NOT NULL
);
CREATE TABLE admins (
  name         TEXT PRIMARY KEY,
  pw_hash      TEXT NOT NULL,
  created_at   INTEGER NOT NULL
);
CREATE TABLE sessions (
  token_hash   TEXT PRIMARY KEY,
  admin        TEXT NOT NULL,
  expires_at   INTEGER NOT NULL
);
CREATE TABLE audit (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  ts           INTEGER NOT NULL,
  who          TEXT NOT NULL,
  action       TEXT NOT NULL,
  device_id    TEXT NOT NULL DEFAULT '',
  detail       TEXT NOT NULL DEFAULT ''
);
CREATE TABLE updates (
  id           TEXT PRIMARY KEY,
  kind         TEXT NOT NULL,
  version      TEXT NOT NULL,
  size         INTEGER NOT NULL,
  sha256       TEXT NOT NULL,
  created_at   INTEGER NOT NULL
);
`,
}

// Open opens (and creates) the database at path.
func Open(path string) (*Store, error) {
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // SQLite: one writer; keeps things simple and safe
	if err := migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

func migrate(db *sql.DB) error {
	var v int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	if v > len(migrations) {
		return fmt.Errorf("database is version %d, newer than this server (%d)", v, len(migrations))
	}
	for ; v < len(migrations); v++ {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[v]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", v+1, err)
		}
		if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version=%d`, v+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func unix(t time.Time) int64 { return t.Unix() }

func fromUnix(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := time.Unix(v.Int64, 0).UTC()
	return &t
}

// ---------------------------------------------------------------- enrollment

// EnrollRequest is a row of enroll_requests.
type EnrollRequest struct {
	RequestID  string
	Kind       string
	IdentityID string
	CSRPEM     string
	InfoJSON   string
	State      string
	ChainPEM   string
	CreatedAt  time.Time
	DecidedAt  *time.Time
}

// AddEnrollRequest stores a new pending request.
func (s *Store) AddEnrollRequest(ctx context.Context, r EnrollRequest) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO enroll_requests
		(request_id,kind,identity_id,csr_pem,info_json,state,created_at) VALUES(?,?,?,?,?,?,?)`,
		r.RequestID, r.Kind, r.IdentityID, r.CSRPEM, r.InfoJSON, r.State, unix(r.CreatedAt))
	return err
}

func scanEnroll(row interface{ Scan(...any) error }) (EnrollRequest, error) {
	var r EnrollRequest
	var chain sql.NullString
	var created int64
	var decided sql.NullInt64
	err := row.Scan(&r.RequestID, &r.Kind, &r.IdentityID, &r.CSRPEM, &r.InfoJSON,
		&r.State, &chain, &created, &decided)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	r.ChainPEM = chain.String
	r.CreatedAt = time.Unix(created, 0).UTC()
	r.DecidedAt = fromUnix(decided)
	return r, err
}

const enrollCols = `request_id,kind,identity_id,csr_pem,info_json,state,chain_pem,created_at,decided_at`

// GetEnrollRequest returns one request.
func (s *Store) GetEnrollRequest(ctx context.Context, id string) (EnrollRequest, error) {
	return scanEnroll(s.db.QueryRowContext(ctx, `SELECT `+enrollCols+` FROM enroll_requests WHERE request_id=?`, id))
}

// ListEnrollRequests returns requests in a state ("" = all), newest first.
func (s *Store) ListEnrollRequests(ctx context.Context, state string) ([]EnrollRequest, error) {
	q := `SELECT ` + enrollCols + ` FROM enroll_requests`
	var args []any
	if state != "" {
		q += ` WHERE state=?`
		args = append(args, state)
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY created_at DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EnrollRequest
	for rows.Next() {
		r, err := scanEnroll(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DecideEnrollRequest sets a pending request to approved (with its chain) or
// rejected.
func (s *Store) DecideEnrollRequest(ctx context.Context, id, state, chainPEM string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE enroll_requests SET state=?, chain_pem=?, decided_at=?
		WHERE request_id=? AND state='pending'`, state, chainPEM, unix(time.Now()), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrNotFound
	}
	return nil
}

// ---------------------------------------------------------------- identities

// Identity is an approved phone.
type Identity struct {
	ID        string
	Kind      string
	Name      string
	CertPEM   string
	NotAfter  time.Time
	Revoked   bool
	CreatedAt time.Time
	LastSeen  *time.Time
}

// PutIdentity inserts or updates an identity (after approval or renewal).
// A new device also gets a device_state row.
func (s *Store) PutIdentity(ctx context.Context, i Identity) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO identities(id,kind,name,cert_pem,not_after,created_at)
		VALUES(?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET cert_pem=excluded.cert_pem, not_after=excluded.not_after`,
		i.ID, i.Kind, i.Name, i.CertPEM, unix(i.NotAfter), unix(time.Now()))
	if err != nil {
		return err
	}
	if i.Kind == "device" {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO device_state(device_id) VALUES(?)`, i.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

const identCols = `id,kind,name,cert_pem,not_after,revoked,created_at,last_seen`

func scanIdentity(row interface{ Scan(...any) error }) (Identity, error) {
	var i Identity
	var notAfter, created int64
	var seen sql.NullInt64
	err := row.Scan(&i.ID, &i.Kind, &i.Name, &i.CertPEM, &notAfter, &i.Revoked, &created, &seen)
	if errors.Is(err, sql.ErrNoRows) {
		return i, ErrNotFound
	}
	i.NotAfter = time.Unix(notAfter, 0).UTC()
	i.CreatedAt = time.Unix(created, 0).UTC()
	i.LastSeen = fromUnix(seen)
	return i, err
}

// GetIdentity returns an identity.
func (s *Store) GetIdentity(ctx context.Context, id string) (Identity, error) {
	return scanIdentity(s.db.QueryRowContext(ctx, `SELECT `+identCols+` FROM identities WHERE id=?`, id))
}

// ListIdentities returns identities of a kind ("" = all).
func (s *Store) ListIdentities(ctx context.Context, kind string) ([]Identity, error) {
	q := `SELECT ` + identCols + ` FROM identities`
	var args []any
	if kind != "" {
		q += ` WHERE kind=?`
		args = append(args, kind)
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY created_at`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Identity
	for rows.Next() {
		i, err := scanIdentity(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// SetName renames an identity.
func (s *Store) SetName(ctx context.Context, id, name string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE identities SET name=? WHERE id=?`, name, id)
	return err
}

// Revoke marks an identity revoked.
func (s *Store) Revoke(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE identities SET revoked=1 WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrNotFound
	}
	return nil
}

// Touch records that an identity was seen now.
func (s *Store) Touch(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE identities SET last_seen=? WHERE id=?`, unix(time.Now()), id)
	return err
}

// ---------------------------------------------------------------- device state

// DeviceState is the server's record of one device.
type DeviceState struct {
	DeviceID        string
	SettingsVersion int64
	SettingsJSON    string
	StatusJSON      string
	StatusAt        *time.Time
}

// GetDeviceState returns a device's state.
func (s *Store) GetDeviceState(ctx context.Context, id string) (DeviceState, error) {
	var d DeviceState
	var status sql.NullString
	var at sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT device_id,settings_version,settings_json,status_json,status_at
		FROM device_state WHERE device_id=?`, id).Scan(&d.DeviceID, &d.SettingsVersion,
		&d.SettingsJSON, &status, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrNotFound
	}
	d.StatusJSON = status.String
	d.StatusAt = fromUnix(at)
	return d, err
}

// SetSettings stores a new settings document and returns its version.
func (s *Store) SetSettings(ctx context.Context, id, settingsJSON string) (int64, error) {
	var v int64
	err := s.db.QueryRowContext(ctx, `UPDATE device_state SET settings_version=settings_version+1, settings_json=?
		WHERE device_id=? RETURNING settings_version`, settingsJSON, id).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	return v, err
}

// ErrChanged is returned when the settings are no longer the ones expected.
var ErrChanged = errors.New("changed meanwhile")

// ReplaceSettings is SetSettings only if the version is still old.
func (s *Store) ReplaceSettings(ctx context.Context, id string, old int64, settingsJSON string) (int64, error) {
	var v int64
	err := s.db.QueryRowContext(ctx, `UPDATE device_state SET settings_version=settings_version+1, settings_json=?
		WHERE device_id=? AND settings_version=? RETURNING settings_version`, settingsJSON, id, old).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrChanged
	}
	return v, err
}

// SettingsAbove raises the version of a phone's settings above v, and returns
// the new one.
func (s *Store) SettingsAbove(ctx context.Context, id string, v int64) (int64, error) {
	_, err := s.db.ExecContext(ctx, `UPDATE device_state SET settings_version=?+1 WHERE device_id=? AND settings_version<=?`, v, id, v)
	return v + 1, err
}

// SaveStatus stores the latest status from a device.
func (s *Store) SaveStatus(ctx context.Context, id, statusJSON string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE device_state SET status_json=?, status_at=? WHERE device_id=?`,
		statusJSON, unix(time.Now()), id)
	return err
}

// AddEvent records an event.
func (s *Store) AddEvent(ctx context.Context, deviceID, kind, severity, detailJSON string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO events(device_id,ts,kind,severity,detail_json) VALUES(?,?,?,?,?)`,
		deviceID, unix(time.Now()), kind, severity, detailJSON)
	return err
}

// Event is a stored event.
type Event struct {
	ID         int64
	DeviceID   string
	TS         time.Time
	Kind       string
	Severity   string
	DetailJSON string
}

// RecentEvents returns the newest events (all devices if deviceID is "").
func (s *Store) RecentEvents(ctx context.Context, deviceID string, limit int) ([]Event, error) {
	q := `SELECT id,device_id,ts,kind,severity,COALESCE(detail_json,'') FROM events`
	var args []any
	if deviceID != "" {
		q += ` WHERE device_id=?`
		args = append(args, deviceID)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var ts int64
		if err := rows.Scan(&e.ID, &e.DeviceID, &ts, &e.Kind, &e.Severity, &e.DetailJSON); err != nil {
			return nil, err
		}
		e.TS = time.Unix(ts, 0).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

// EventsAfter returns events with id > after, oldest first.
func (s *Store) EventsAfter(ctx context.Context, after int64, limit int) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,device_id,ts,kind,severity,COALESCE(detail_json,'')
		FROM events WHERE id>? ORDER BY id LIMIT ?`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var ts int64
		if err := rows.Scan(&e.ID, &e.DeviceID, &ts, &e.Kind, &e.Severity, &e.DetailJSON); err != nil {
			return nil, err
		}
		e.TS = time.Unix(ts, 0).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

// LastEventID returns the newest event id (0 if none).
func (s *Store) LastEventID(ctx context.Context) (int64, error) {
	var n sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MAX(id) FROM events`).Scan(&n)
	return n.Int64, err
}

// ---------------------------------------------------------------- key/value

// GetKV returns a stored value ("" if unset).
func (s *Store) GetKV(ctx context.Context, k string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT v FROM kv WHERE k=?`, k).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// SetKV stores a value.
func (s *Store) SetKV(ctx context.Context, k, v string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, k, v)
	return err
}

// ---------------------------------------------------------------- alerts

// Alert is a raised (and maybe cleared) alert.
type Alert struct {
	ID        int64
	Key       string // identifies the condition, e.g. "offline:<device>"
	DeviceID  string
	Kind      string
	Severity  string
	Text      string
	RaisedAt  time.Time
	ClearedAt *time.Time
}

// ActiveAlertKeys returns the keys of alerts not yet cleared.
func (s *Store) ActiveAlertKeys(ctx context.Context) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key,id FROM alerts WHERE cleared_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var k string
		var id int64
		if err := rows.Scan(&k, &id); err != nil {
			return nil, err
		}
		out[k] = id
	}
	return out, rows.Err()
}

// AddAlert stores a new alert. One-shot alerts are stored already cleared.
func (s *Store) AddAlert(ctx context.Context, a Alert, oneShot bool) (int64, error) {
	now := unix(time.Now())
	var cleared any
	if oneShot {
		cleared = now
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO alerts(key,device_id,kind,severity,text,raised_at,cleared_at)
		VALUES(?,?,?,?,?,?,?)`, a.Key, a.DeviceID, a.Kind, a.Severity, a.Text, now, cleared)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// ClearAlert marks an alert cleared.
func (s *Store) ClearAlert(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE alerts SET cleared_at=? WHERE id=? AND cleared_at IS NULL`, unix(time.Now()), id)
	return err
}

// RecentAlerts returns the newest alerts; activeOnly limits to uncleared ones.
func (s *Store) RecentAlerts(ctx context.Context, activeOnly bool, limit int) ([]Alert, error) {
	q := `SELECT id,key,device_id,kind,severity,text,raised_at,cleared_at FROM alerts`
	if activeOnly {
		q += ` WHERE cleared_at IS NULL`
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Alert
	for rows.Next() {
		var a Alert
		var raised int64
		var cleared sql.NullInt64
		if err := rows.Scan(&a.ID, &a.Key, &a.DeviceID, &a.Kind, &a.Severity, &a.Text, &raised, &cleared); err != nil {
			return nil, err
		}
		a.RaisedAt = time.Unix(raised, 0).UTC()
		a.ClearedAt = fromUnix(cleared)
		out = append(out, a)
	}
	return out, rows.Err()
}
