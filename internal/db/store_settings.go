package db

import (
	"context"
	"database/sql"
	"errors"
)

// GetSetting returns the stored value of a settings row. found is false when
// the key is absent; an empty value with found=true is a stored empty string.
func (s *Store) GetSetting(ctx context.Context, key string) (value string, found bool, err error) {
	err = s.queryRow(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

// SetSetting inserts or replaces a settings row in the single transaction of
// the caller (WithTx), so settings changes are atomic with other writes.
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.exec(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}
