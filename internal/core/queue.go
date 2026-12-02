package core

import (
	"context"
	"fmt"
	"regexp"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
	"github.com/spacingmind/lazypost/internal/queue"
)

// Queue: per-channel weekly slots in the channel's timezone. "Add to queue"
// (CreatePost/UpdatePost mode queue) resolves slots through internal/queue.

var timeOfDayPattern = regexp.MustCompile(`^([01]\d|2[0-3]):([0-5]\d)$`)

func (s *Engine) GetQueue(ctx context.Context, channelID int64) ([]domain.QueueSlot, error) {
	if _, err := s.store.GetChannel(ctx, channelID); err != nil {
		return nil, err
	}
	return s.store.ListQueueSlots(ctx, channelID)
}

// SetQueue replaces the channel's whole slot set. Weekday must be 0 (Sunday)
// .. 6 and the time a strict "HH:MM" 24h value; duplicates are rejected with
// a field path like "slots[2].time_of_day".
func (s *Engine) SetQueue(ctx context.Context, channelID int64, slots []domain.QueueSlot) ([]domain.QueueSlot, error) {
	if _, err := s.store.GetChannel(ctx, channelID); err != nil {
		return nil, err
	}
	fields := map[string]string{}
	seen := map[string]bool{}
	for i, sl := range slots {
		f := fmt.Sprintf("slots[%d]", i)
		if sl.Weekday < time.Sunday || sl.Weekday > time.Saturday {
			fields[f+".weekday"] = "must be 0 (Sunday) through 6 (Saturday)"
			continue
		}
		if !timeOfDayPattern.MatchString(sl.TimeOfDay) {
			fields[f+".time_of_day"] = "must be a 24h HH:MM time, e.g. 09:00"
			continue
		}
		key := fmt.Sprintf("%d-%s", int(sl.Weekday), sl.TimeOfDay)
		if seen[key] {
			fields[f+".time_of_day"] = "duplicate slot"
			continue
		}
		seen[key] = true
	}
	if err := validationErr(fields); err != nil {
		return nil, err
	}
	return s.store.ReplaceQueueSlots(ctx, channelID, slots)
}

// NextFreeSlot returns the channel's next queue slot (UTC) that no target
// is scheduled for yet.
func (s *Engine) NextFreeSlot(ctx context.Context, channelID int64) (time.Time, error) {
	ch, err := s.store.GetChannel(ctx, channelID)
	if err != nil {
		return time.Time{}, err
	}
	slots, err := s.store.ListQueueSlots(ctx, channelID)
	if err != nil {
		return time.Time{}, err
	}
	if len(slots) == 0 {
		return time.Time{}, fmt.Errorf("channel %d has no queue slots: %w", channelID, domain.ErrNotFound)
	}
	loc := s.channelLoc(ch.Timezone)
	t, ok := queue.NextSlot(slots, loc, s.now().UTC(), func(t time.Time) bool {
		taken, err := s.store.HasScheduledTargetAt(ctx, channelID, t)
		return err == nil && taken
	})
	if !ok {
		return time.Time{}, fmt.Errorf("channel %d has no free queue slot within 366 days", channelID)
	}
	return t, nil
}
