package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Update is a package the phones can install. Its file is
// named after the ID.
type Update struct {
	ID, Kind, Version, SHA256 string
	Size                      int64
	CreatedAt                 time.Time
}

// AddUpdate records a stored package.
func (s *Store) AddUpdate(ctx context.Context, u Update) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO updates(id,kind,version,size,sha256,created_at) VALUES(?,?,?,?,?,?)`,
		u.ID, u.Kind, u.Version, u.Size, u.SHA256, unix(time.Now()))
	return err
}

// ListUpdates returns the packages, newest first.
func (s *Store) ListUpdates(ctx context.Context) ([]Update, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,kind,version,size,sha256,created_at FROM updates ORDER BY created_at DESC, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Update
	for rows.Next() {
		var u Update
		var ts int64
		if err := rows.Scan(&u.ID, &u.Kind, &u.Version, &u.Size, &u.SHA256, &ts); err != nil {
			return nil, err
		}
		u.CreatedAt = time.Unix(ts, 0).UTC()
		out = append(out, u)
	}
	return out, rows.Err()
}

// GetUpdate returns one package.
func (s *Store) GetUpdate(ctx context.Context, id string) (Update, error) {
	u := Update{ID: id}
	var ts int64
	err := s.db.QueryRowContext(ctx, `SELECT kind,version,size,sha256,created_at FROM updates WHERE id=?`, id).
		Scan(&u.Kind, &u.Version, &u.Size, &u.SHA256, &ts)
	if errors.Is(err, sql.ErrNoRows) {
		return u, ErrNotFound
	}
	u.CreatedAt = time.Unix(ts, 0).UTC()
	return u, err
}

// DeleteUpdate forgets a package.
func (s *Store) DeleteUpdate(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM updates WHERE id=?`, id)
	return err
}
