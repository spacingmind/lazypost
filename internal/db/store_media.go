package db

import (
	"context"
	"database/sql"
	"errors"

	"github.com/spacingmind/lazypost/internal/domain"
)

const mediaCols = `id, workspace_id, path, original_name, mime, size, width, height, checksum, source_url, created_at`

func scanMedia(sc interface{ Scan(...any) error }) (domain.Media, error) {
	var m domain.Media
	var created int64
	err := sc.Scan(&m.ID, &m.WorkspaceID, &m.Path, &m.OriginalName, &m.Mime, &m.Size,
		&m.Width, &m.Height, &m.Checksum, &m.SourceURL, &created)
	if err != nil {
		return domain.Media{}, err
	}
	m.CreatedAt = timeFromUnix(created)
	return m, nil
}

// InsertMedia inserts a media row (already stored on disk by the service)
// and fills back ID and timestamps.
func (s *Store) InsertMedia(ctx context.Context, m *domain.Media) error {
	res, err := s.exec(ctx, `INSERT INTO media
		(workspace_id, path, original_name, mime, size, width, height, checksum, source_url, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		DefaultWorkspaceID, m.Path, m.OriginalName, m.Mime, m.Size, m.Width, m.Height,
		m.Checksum, m.SourceURL, unix(nowUTC()))
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	m.ID = id
	m.WorkspaceID = DefaultWorkspaceID
	m.CreatedAt = nowUTC()
	return nil
}

// MediaByID returns one media row or domain.ErrNotFound.
func (s *Store) MediaByID(ctx context.Context, id int64) (domain.Media, error) {
	m, err := scanMedia(s.queryRow(ctx, `SELECT `+mediaCols+` FROM media WHERE id = ?`, id))
	return m, notFound("get media", err)
}

// MediaByChecksum dedupes uploads: the same bytes are stored once.
func (s *Store) MediaByChecksum(ctx context.Context, checksum string) (domain.Media, bool, error) {
	m, err := scanMedia(s.queryRow(ctx,
		`SELECT `+mediaCols+` FROM media WHERE workspace_id = ? AND checksum = ?`, DefaultWorkspaceID, checksum))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Media{}, false, nil
		}
		return domain.Media{}, false, err
	}
	return m, true, nil
}
