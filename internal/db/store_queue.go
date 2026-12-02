package db

import (
	"context"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
)

// Queue slot repositories. Slots are weekly (weekday + local "HH:MM") and
// belong to one channel; "add to queue" resolves them through internal/queue.

// ListQueueSlots returns the channel's slots ordered by day then time.
func (s *Store) ListQueueSlots(ctx context.Context, channelID int64) ([]domain.QueueSlot, error) {
	rows, err := s.query(ctx,
		`SELECT id, channel_id, day_of_week, time_of_day FROM queue_slots
		 WHERE channel_id = ? ORDER BY day_of_week, time_of_day`, channelID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []domain.QueueSlot
	for rows.Next() {
		var sl domain.QueueSlot
		var dow int
		if err := rows.Scan(&sl.ID, &sl.ChannelID, &dow, &sl.TimeOfDay); err != nil {
			return nil, err
		}
		if dow >= 0 && dow <= 6 {
			sl.Weekday = time.Weekday(dow)
		}
		out = append(out, sl)
	}
	return out, rows.Err()
}

// ReplaceQueueSlots replaces the channel's whole slot set in one transaction
// and returns the stored rows with their ids.
func (s *Store) ReplaceQueueSlots(ctx context.Context, channelID int64, slots []domain.QueueSlot) ([]domain.QueueSlot, error) {
	var out []domain.QueueSlot
	err := s.WithTx(ctx, func(tx *Store) error {
		if _, err := tx.exec(ctx, `DELETE FROM queue_slots WHERE channel_id = ?`, channelID); err != nil {
			return err
		}
		out = out[:0]
		for _, sl := range slots {
			res, err := tx.exec(ctx,
				`INSERT INTO queue_slots (channel_id, day_of_week, time_of_day) VALUES (?, ?, ?)`,
				channelID, int(sl.Weekday), sl.TimeOfDay)
			if err != nil {
				return err
			}
			id, err := res.LastInsertId()
			if err != nil {
				return err
			}
			sl.ID = id
			sl.ChannelID = channelID
			out = append(out, sl)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
