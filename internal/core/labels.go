package core

import (
	"context"
	"strings"

	"github.com/spacingmind/lazypost/internal/db"
	"github.com/spacingmind/lazypost/internal/domain"
)

// Labels: small taxonomy for filtering the posts list.

func (s *Engine) ListLabels(ctx context.Context) ([]domain.Label, error) {
	return s.store.ListLabels(ctx)
}

func (s *Engine) CreateLabel(ctx context.Context, name, color string) (domain.Label, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return domain.Label{}, domain.NewValidationError("name", "a label needs a name")
	}
	var out domain.Label
	err := s.store.WithTx(ctx, func(tx *db.Store) error {
		if _, found, err := tx.LabelByName(ctx, name); err != nil {
			return err
		} else if found {
			return domain.NewValidationError("name", "a label with this name already exists")
		}
		l := domain.Label{Name: name, Color: color}
		if err := tx.InsertLabel(ctx, &l); err != nil {
			return err
		}
		out = l
		return nil
	})
	if err != nil {
		return domain.Label{}, err
	}
	return out, nil
}

func (s *Engine) UpdateLabel(ctx context.Context, id int64, name, color string) (domain.Label, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return domain.Label{}, domain.NewValidationError("name", "a label needs a name")
	}
	var out domain.Label
	err := s.store.WithTx(ctx, func(tx *db.Store) error {
		if _, err := tx.LabelByID(ctx, id); err != nil {
			return err
		}
		if existing, found, err := tx.LabelByName(ctx, name); err != nil {
			return err
		} else if found && existing.ID != id {
			return domain.NewValidationError("name", "a label with this name already exists")
		}
		if err := tx.UpdateLabel(ctx, id, name, color); err != nil {
			return err
		}
		l, err := tx.LabelByID(ctx, id)
		out = l
		return err
	})
	if err != nil {
		return domain.Label{}, err
	}
	return out, nil
}

func (s *Engine) DeleteLabel(ctx context.Context, id int64) error {
	return s.store.DeleteLabel(ctx, id)
}
