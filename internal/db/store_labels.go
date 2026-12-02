package db

import (
	"context"
	"database/sql"
	"errors"

	"github.com/spacingmind/lazypost/internal/domain"
)

// Label repositories.

func scanLabel(sc interface{ Scan(...any) error }) (domain.Label, error) {
	var l domain.Label
	err := sc.Scan(&l.ID, &l.WorkspaceID, &l.Name, &l.Color)
	return l, err
}

// ListLabels returns all labels of the workspace ordered by name.
func (s *Store) ListLabels(ctx context.Context) ([]domain.Label, error) {
	rows, err := s.query(ctx, `SELECT id, workspace_id, name, color FROM labels WHERE workspace_id = ? ORDER BY name`, DefaultWorkspaceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []domain.Label
	for rows.Next() {
		l, err := scanLabel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// LabelByName finds a label by its (workspace-unique) name.
func (s *Store) LabelByName(ctx context.Context, name string) (domain.Label, bool, error) {
	l, err := scanLabel(s.queryRow(ctx, `SELECT id, workspace_id, name, color FROM labels WHERE workspace_id = ? AND name = ?`, DefaultWorkspaceID, name))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Label{}, false, nil
		}
		return domain.Label{}, false, err
	}
	return l, true, nil
}

// LabelByID returns one label or domain.ErrNotFound.
func (s *Store) LabelByID(ctx context.Context, id int64) (domain.Label, error) {
	l, err := scanLabel(s.queryRow(ctx, `SELECT id, workspace_id, name, color FROM labels WHERE id = ?`, id))
	return l, notFound("get label", err)
}

// InsertLabel creates a label and fills back its id.
func (s *Store) InsertLabel(ctx context.Context, l *domain.Label) error {
	res, err := s.exec(ctx, `INSERT INTO labels (workspace_id, name, color) VALUES (?, ?, ?)`,
		DefaultWorkspaceID, l.Name, l.Color)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	l.ID = id
	l.WorkspaceID = DefaultWorkspaceID
	return nil
}

// UpdateLabel renames or recolors a label.
func (s *Store) UpdateLabel(ctx context.Context, id int64, name, color string) error {
	return s.execAffected(ctx, "update label", `UPDATE labels SET name = ?, color = ? WHERE id = ?`, name, color, id)
}

// DeleteLabel removes the label; posts lose it through the ON DELETE CASCADE
// on post_labels.
func (s *Store) DeleteLabel(ctx context.Context, id int64) error {
	return s.execAffected(ctx, "delete label", `DELETE FROM labels WHERE id = ?`, id)
}
