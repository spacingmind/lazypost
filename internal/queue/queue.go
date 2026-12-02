// Package queue computes when a queued post goes out: the next free weekly
// slot of a channel, in that channel's timezone, with explicit DST rules.
// It is pure — no storage, no clock — so it is fully covered by table tests.
package queue

import (
	"sort"
	"strconv"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
)

// DST rules.
//
// A nonexistent local time (spring-forward gap) is skipped to the first valid
// instant after the gap for that day's slot: time.Date normalisation is used
// as the starting point, guarded so the result is deterministic and never
// earlier than the requested wall time on that date. Example: a 02:30 slot
// on 2026-03-08 in America/New_York (gap 02:00->03:00) publishes at 03:00 EDT,
// i.e. 07:00 UTC — the first instant whose wall clock is at or past 02:30.
//
// An ambiguous local time (fall-back overlap) uses the first occurrence: the
// earliest instant whose wall clock shows the slot time on that date.
// Example: a 01:30 slot on 2026-11-01 in America/New_York (overlap
// 01:00->02:00) publishes at 01:30 EDT (05:30 UTC), not the later 01:30 EST.
//
// All comparisons with `after` are absolute instants, and results are
// returned in UTC.

// maxDays is how far ahead NextSlot searches: the current day plus the next
// 366 days, so a weekly slot is always found even across a leap day.
const maxDays = 366

// NextSlot returns the first slot instant strictly after `after`, in local
// wall time `loc`, for which taken is false (taken == nil means every slot is
// free). Slots are weekly (weekday + "HH:MM" time of day). The ok result is
// false when no free slot exists within 366 days or every slot's time of day
// is malformed (malformed slots are skipped).
func NextSlot(slots []domain.QueueSlot, loc *time.Location, after time.Time, taken func(time.Time) bool) (time.Time, bool) {
	if loc == nil {
		loc = time.UTC
	}
	type slotTime struct{ hh, mm int }
	byDay := make([][]slotTime, 7)
	for _, s := range slots {
		hh, mm, ok := parseTimeOfDay(s.TimeOfDay)
		if !ok {
			continue
		}
		d := int(s.Weekday) % 7
		byDay[d] = append(byDay[d], slotTime{hh, mm})
	}
	for _, list := range byDay {
		sort.Slice(list, func(i, j int) bool { return list[i].hh*60+list[i].mm < list[j].hh*60+list[j].mm })
	}

	a := after.In(loc)
	// Anchor at noon: some zones (America/Havana, America/Santiago, ...) skip
	// local midnight on the DST day, and midnight + AddDate(1 day) would then
	// land on the same date again, repeating one weekday and skipping the next.
	day := time.Date(a.Year(), a.Month(), a.Day(), 12, 0, 0, 0, loc)
	for i := 0; i <= maxDays; i++ {
		d := day.AddDate(0, 0, i) // wall-clock day arithmetic, DST-safe
		for _, st := range byDay[int(d.Weekday())] {
			t := wallClock(d, st.hh, st.mm)
			if !t.After(after) {
				continue // strictly after `after`; an equal slot is taken
			}
			if taken != nil && taken(t) {
				continue
			}
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// parseTimeOfDay parses a strict "HH:MM" 24h time of day.
func parseTimeOfDay(s string) (hh, mm int, ok bool) {
	if len(s) != 5 || s[2] != ':' {
		return 0, 0, false
	}
	hh, err := strconv.Atoi(s[0:2])
	if err != nil {
		return 0, 0, false
	}
	mm, err = strconv.Atoi(s[3:5])
	if err != nil {
		return 0, 0, false
	}
	if hh > 23 || mm > 59 || hh < 0 || mm < 0 {
		return 0, 0, false
	}
	return hh, mm, true
}

// sameDate reports whether t falls on the calendar date of day in loc.
func sameDate(t, day time.Time, loc *time.Location) bool {
	ty, tm, td := t.In(loc).Date()
	dy, dm, dd := day.In(loc).Date()
	return ty == dy && tm == dm && td == dd
}

// wallClock resolves the requested wall time on the date of `day` in day's
// location, applying the DST rules from the package comment.
func wallClock(day time.Time, hh, mm int) time.Time {
	loc := day.Location()
	want := hh*60 + mm
	t := time.Date(day.Year(), day.Month(), day.Day(), hh, mm, 0, 0, loc)
	if wallMinute(t.In(loc)) != want || !sameDate(t, day, loc) {
		// Nonexistent wall time (spring forward). time.Date normalises a gap
		// time by reinterpreting it with the other offset, which lands before
		// the gap: earlier the same day, or even on the previous date when the
		// gap starts at midnight. Step forward minute by minute (bounded by 3h)
		// to the first valid instant on the requested date whose wall clock is
		// at or past the requested slot time; for a slot inside the gap that is
		// exactly the gap end.
		for i := 0; i < 3*60 && (!sameDate(t, day, loc) || wallMinute(t.In(loc)) < want); i++ {
			t = t.Add(time.Minute)
		}
		return t
	}
	// The wall time exists. A fall-back overlap produces two instants with
	// the same wall time; use the first occurrence by probing +/-4h around
	// time.Date's pick (transitions are on 15-minute boundaries or coarser
	// in every IANA zone) and keeping the earliest match.
	first := t
	for off := -4 * time.Hour; off <= 4*time.Hour; off += 15 * time.Minute {
		u := t.Add(off)
		ul := u.In(loc)
		if ul.Year() == day.Year() && ul.Month() == day.Month() && ul.Day() == day.Day() &&
			ul.Hour() == hh && ul.Minute() == mm && u.Before(first) {
			first = u
		}
	}
	return first
}

func wallMinute(t time.Time) int { return t.Hour()*60 + t.Minute() }
