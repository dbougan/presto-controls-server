package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// PutAdmin creates an admin or replaces the password, which also
// ends that admin's sessions.
func (s *Store) PutAdmin(ctx context.Context, name, pwHash string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO admins(name,pw_hash,created_at) VALUES(?,?,?)
		ON CONFLICT(name) DO UPDATE SET pw_hash=excluded.pw_hash`, name, pwHash, unix(time.Now())); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE admin=?`, name); err != nil {
		return err
	}
	return tx.Commit()
}

// AdminHash returns an admin's password hash.
func (s *Store) AdminHash(ctx context.Context, name string) (string, error) {
	var h string
	err := s.db.QueryRowContext(ctx, `SELECT pw_hash FROM admins WHERE name=?`, name).Scan(&h)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return h, err
}

// ListAdmins returns the admins' names.
func (s *Store) ListAdmins(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM admins ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// DeleteAdmin removes an admin and ends their sessions.
func (s *Store) DeleteAdmin(ctx context.Context, name string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE admin=?`, name); err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM admins WHERE name=?`, name)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrNotFound
	}
	return nil
}

// AddSession stores a login session (by token hash) and drops expired ones.
func (s *Store) AddSession(ctx context.Context, tokenHash, admin string, expires time.Time) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at<?`, unix(time.Now())); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions(token_hash,admin,expires_at) VALUES(?,?,?)`,
		tokenHash, admin, unix(expires))
	return err
}

// SessionAdmin returns whose valid session this is.
func (s *Store) SessionAdmin(ctx context.Context, tokenHash string) (string, error) {
	var a string
	err := s.db.QueryRowContext(ctx, `SELECT admin FROM sessions WHERE token_hash=? AND expires_at>?`,
		tokenHash, unix(time.Now())).Scan(&a)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return a, err
}

// DeleteSession logs out.
func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash=?`, tokenHash)
	return err
}

// AuditEntry is one line of the change log.
type AuditEntry struct {
	ID                            int64
	TS                            time.Time
	Who, Action, DeviceID, Detail string
}

// Audit records who did what.
func (s *Store) Audit(ctx context.Context, who, action, deviceID, detail string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO audit(ts,who,action,device_id,detail) VALUES(?,?,?,?,?)`,
		unix(time.Now()), who, action, deviceID, detail)
	return err
}

// RecentAudit returns the newest entries first.
func (s *Store) RecentAudit(ctx context.Context, limit int) ([]AuditEntry, error) {
	return s.audit(ctx, `SELECT id,ts,who,action,device_id,detail FROM audit ORDER BY id DESC LIMIT ?`, limit)
}

func (s *Store) audit(ctx context.Context, query string, args ...any) ([]AuditEntry, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		var ts int64
		if err := rows.Scan(&e.ID, &ts, &e.Who, &e.Action, &e.DeviceID, &e.Detail); err != nil {
			return nil, err
		}
		e.TS = time.Unix(ts, 0).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}
