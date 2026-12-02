package queue

import (
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
)

// weekdaySlots builds Mon-Fri slots at the given times, in order.
func weekdaySlots(times ...string) []domain.QueueSlot {
	var out []domain.QueueSlot
	for _, wd := range []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday} {
		for _, tm := range times {
			out = append(out, domain.QueueSlot{Weekday: wd, TimeOfDay: tm})
		}
	}
	return out
}

func slotAt(t *testing.T, y int, m time.Month, d, hh, mm int, loc *time.Location) time.Time {
	t.Helper()
	return time.Date(y, m, d, hh, mm, 0, 0, loc)
}

func mustLoc(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatalf("load %s: %v", name, err)
	}
	return loc
}

// TestQueueNextFreeSlotHoChiMinh covers AC 5 in a DST-free zone (UTC+7 all
// year): normal weekdays, weekend roll-over and an `after` exactly equal to
// a slot (which must be skipped, results being strictly after).
func TestQueueNextFreeSlotHoChiMinh(t *testing.T) {
	loc := mustLoc(t, "Asia/Ho_Chi_Minh")
	slots := weekdaySlots("09:00", "15:00")
	// 2026-03-06 is a Friday, 2026-03-09 the following Monday.
	cases := []struct {
		name  string
		after time.Time
		want  time.Time // in UTC
	}{
		{
			"mid-morning friday",
			slotAt(t, 2026, time.March, 6, 8, 0, loc),
			slotAt(t, 2026, time.March, 6, 9, 0, loc).UTC(),
		},
		{
			"after exactly equal to the 09:00 slot",
			slotAt(t, 2026, time.March, 6, 9, 0, loc),
			slotAt(t, 2026, time.March, 6, 15, 0, loc).UTC(),
		},
		{
			"one second before the afternoon slot",
			slotAt(t, 2026, time.March, 6, 14, 59, loc).Add(time.Second),
			slotAt(t, 2026, time.March, 6, 15, 0, loc).UTC(),
		},
		{
			"after exactly equal to the 15:00 slot rolls to monday",
			slotAt(t, 2026, time.March, 6, 15, 0, loc),
			slotAt(t, 2026, time.March, 9, 9, 0, loc).UTC(),
		},
		{
			"friday evening rolls over the weekend",
			slotAt(t, 2026, time.March, 6, 21, 30, loc),
			slotAt(t, 2026, time.March, 9, 9, 0, loc).UTC(),
		},
		{
			"saturday midday rolls to monday",
			slotAt(t, 2026, time.March, 7, 12, 0, loc),
			slotAt(t, 2026, time.March, 9, 9, 0, loc).UTC(),
		},
		{
			"sunday evening rolls to monday",
			slotAt(t, 2026, time.March, 8, 23, 0, loc),
			slotAt(t, 2026, time.March, 9, 9, 0, loc).UTC(),
		},
	}
	for _, tc := range cases {
		got, ok := NextSlot(slots, loc, tc.after, nil)
		if !ok {
			t.Errorf("%s: no slot found", tc.name)
			continue
		}
		if !got.Equal(tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got.UTC(), tc.want.UTC())
		}
		if got.Location() != time.UTC {
			t.Errorf("%s: result must be in UTC, got %v", tc.name, got.Location())
		}
	}
}

// TestQueueNextFreeSlotDST covers AC 5 in a DST zone: America/New_York,
// spring forward 2026-03-08 (gap 02:00->03:00) and fall back 2026-11-01
// (overlap 01:00->02:00).
func TestQueueNextFreeSlotDST(t *testing.T) {
	loc := mustLoc(t, "America/New_York")
	sun := func(tm string) domain.QueueSlot {
		return domain.QueueSlot{Weekday: time.Sunday, TimeOfDay: tm}
	}
	// 2026-03-08 (Sunday) spring forward: 02:30 does not exist.
	slots := []domain.QueueSlot{sun("02:30")}
	got, ok := NextSlot(slots, loc, slotAt(t, 2026, time.March, 7, 23, 0, loc), nil)
	if !ok {
		t.Fatal("spring forward: no slot found")
	}
	// Skipped to the first valid instant after the gap: 03:00 EDT == 07:00 UTC.
	want := slotAt(t, 2026, time.March, 8, 3, 0, loc).UTC()
	if !got.Equal(want) {
		t.Fatalf("spring forward 02:30 slot: got %v, want %v (03:00 EDT, the gap end)", got.UTC(), want.UTC())
	}

	// The same Sunday still has a normal slot later in the day.
	got, ok = NextSlot([]domain.QueueSlot{sun("09:00")}, loc, slotAt(t, 2026, time.March, 8, 3, 0, loc).Add(time.Minute), nil)
	if !ok || !got.Equal(slotAt(t, 2026, time.March, 8, 9, 0, loc).UTC()) {
		t.Fatalf("post-gap 09:00 slot: got %v ok=%v", got.UTC(), ok)
	}

	// 2026-11-01 (Sunday) fall back: 01:30 exists twice; the first
	// occurrence (01:30 EDT == 05:30 UTC) is used.
	slots = []domain.QueueSlot{sun("01:30")}
	got, ok = NextSlot(slots, loc, slotAt(t, 2026, time.October, 31, 23, 0, loc), nil)
	if !ok {
		t.Fatal("fall back: no slot found")
	}
	want = time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC) // 01:30 EDT
	if !got.Equal(want) {
		t.Fatalf("ambiguous 01:30 slot: got %v, want %v (first occurrence, 01:30 EDT)", got.UTC(), want.UTC())
	}

	// 02:30 on the same day is unambiguous (EST) and comes after the overlap.
	got, ok = NextSlot([]domain.QueueSlot{sun("02:30")}, loc, slotAt(t, 2026, time.October, 31, 23, 0, loc), nil)
	if !ok {
		t.Fatal("fall back 02:30: no slot found")
	}
	want = time.Date(2026, 11, 1, 7, 30, 0, 0, time.UTC) // 02:30 EST
	if !got.Equal(want) {
		t.Fatalf("unambiguous 02:30 slot: got %v, want %v (02:30 EST)", got.UTC(), want.UTC())
	}

	// An `after` inside the overlap, exactly at the second 01:30, must pick
	// the next slot occurrence (the following week's 01:30 EST is the next
	// instant strictly after it).
	after := time.Date(2026, 11, 1, 6, 30, 0, 0, time.UTC) // 01:30 EST, second occurrence
	got, ok = NextSlot(slots, loc, after, nil)
	if !ok {
		t.Fatal("no slot after second occurrence")
	}
	want = time.Date(2026, 11, 8, 6, 30, 0, 0, time.UTC) // 2026-11-08 01:30 EST
	if !got.Equal(want) {
		t.Fatalf("after second 01:30: got %v, want %v", got.UTC(), want.UTC())
	}
}

func TestQueueSkipsTakenSlots(t *testing.T) {
	loc := mustLoc(t, "Asia/Ho_Chi_Minh")
	// A Monday-only queue: the next two Mondays are busy.
	mondayOnly := []domain.QueueSlot{{Weekday: time.Monday, TimeOfDay: "09:00"}}
	takenCount := 0
	taken := func(time.Time) bool {
		takenCount++
		return takenCount <= 2
	}
	got, ok := NextSlot(mondayOnly, loc, slotAt(t, 2026, time.March, 2, 0, 0, loc), taken)
	if !ok {
		t.Fatal("no slot found")
	}
	// 2026-03-02 and 03-09 are taken; expect 2026-03-16 09:00 (+07) == 02:00 UTC.
	want := time.Date(2026, 3, 16, 2, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("got %v, want %v", got.UTC(), want.UTC())
	}

	// Same-day skipping across several slots per day.
	all := weekdaySlots("09:00", "12:00", "15:00")
	busy := map[string]bool{
		time.Date(2026, 3, 6, 2, 0, 0, 0, time.UTC).Format(time.RFC3339):  true, // Fri 09:00
		time.Date(2026, 3, 6, 5, 0, 0, 0, time.UTC).Format(time.RFC3339):  true, // Fri 12:00
		time.Date(2026, 3, 6, 8, 0, 0, 0, time.UTC).Format(time.RFC3339):  true, // Fri 15:00
		time.Date(2026, 3, 9, 2, 0, 0, 0, time.UTC).Format(time.RFC3339):  true, // Mon 09:00
		time.Date(2026, 3, 9, 5, 0, 0, 0, time.UTC).Format(time.RFC3339):  true, // Mon 12:00
		time.Date(2026, 3, 9, 8, 0, 0, 0, time.UTC).Format(time.RFC3339):  true, // Mon 15:00
		time.Date(2026, 3, 10, 2, 0, 0, 0, time.UTC).Format(time.RFC3339): true, // Tue 09:00
	}
	got, ok = NextSlot(all, loc, slotAt(t, 2026, time.March, 6, 8, 0, loc), func(t time.Time) bool {
		return busy[t.UTC().Format(time.RFC3339)]
	})
	if !ok {
		t.Fatal("no slot found")
	}
	want = time.Date(2026, 3, 10, 5, 0, 0, 0, time.UTC) // Tue 12:00 +07
	if !got.Equal(want) {
		t.Fatalf("got %v, want %v", got.UTC(), want.UTC())
	}
}

func TestQueueNoSlotsAndMalformed(t *testing.T) {
	loc := mustLoc(t, "Asia/Ho_Chi_Minh")
	if _, ok := NextSlot(nil, loc, time.Now(), nil); ok {
		t.Fatal("no slots must return ok=false")
	}
	if _, ok := NextSlot(nil, nil, time.Now(), nil); ok {
		t.Fatal("nil location must not panic and return ok=false")
	}
	bad := []domain.QueueSlot{
		{Weekday: time.Monday, TimeOfDay: "9:00"},   // not HH:MM
		{Weekday: time.Monday, TimeOfDay: "2400"},   // missing colon
		{Weekday: time.Monday, TimeOfDay: "24:00"},  // hour out of range
		{Weekday: time.Monday, TimeOfDay: "09:60"},  // minute out of range
		{Weekday: time.Monday, TimeOfDay: "09x:00"}, // garbage
	}
	if _, ok := NextSlot(bad, loc, time.Now(), nil); ok {
		t.Fatal("malformed slots must be skipped, ok=false")
	}
	// A weekday out of range is folded with %7 rather than dropped.
	odd := []domain.QueueSlot{{Weekday: time.Weekday(8), TimeOfDay: "09:00"}} // 8 % 7 == Monday
	if _, ok := NextSlot(odd, loc, time.Date(2026, 3, 2, 0, 0, 0, 0, loc), nil); !ok {
		t.Fatal("weekday 8 should fold to Monday")
	}
}

func TestQueueFindsSlotWithin366Days(t *testing.T) {
	// A far-future `after` still finds a slot the same weekday next year.
	loc := mustLoc(t, "Asia/Ho_Chi_Minh")
	after := time.Date(2027, 6, 1, 0, 0, 0, 0, loc)
	got, ok := NextSlot(weekdaySlots("09:00"), loc, after, nil)
	if !ok {
		t.Fatal("expected a slot within 366 days")
	}
	if got.Before(after) {
		t.Fatalf("slot %v is before after %v", got, after)
	}
}

// TestQueueMidnightDSTGap: in zones whose DST gap starts at local midnight
// (America/Havana, America/Santiago) the day loop must neither repeat a weekday
// nor skip the transition day, and a 00:30 slot lands on the first valid instant.
func TestQueueMidnightDSTGap(t *testing.T) {
	utc := func(y int, m time.Month, d, h, mi int) time.Time { return time.Date(y, m, d, h, mi, 0, 0, time.UTC) }
	cases := []struct {
		zone  string
		slots []domain.QueueSlot
		after time.Time
		want  []time.Time // successive free slots
	}{
		{ // Havana: 2026-03-08 00:00 -> 01:00 (gap), CST -05:00 -> CDT -04:00
			zone:  "America/Havana",
			slots: []domain.QueueSlot{{Weekday: time.Saturday, TimeOfDay: "00:30"}, {Weekday: time.Sunday, TimeOfDay: "00:30"}, {Weekday: time.Monday, TimeOfDay: "00:30"}},
			after: utc(2026, time.March, 6, 12, 0),
			want: []time.Time{
				utc(2026, time.March, 7, 5, 30), // Sat 00:30 CST
				utc(2026, time.March, 8, 5, 0),  // Sun 00:30 does not exist -> 01:00 CDT
				utc(2026, time.March, 9, 4, 30), // Mon 00:30 CDT
			},
		},
		{ // Santiago: 2026-09-06 00:00 -> 01:00 (gap), CLT -04:00 -> CLST -03:00
			zone:  "America/Santiago",
			slots: []domain.QueueSlot{{Weekday: time.Saturday, TimeOfDay: "00:30"}, {Weekday: time.Sunday, TimeOfDay: "00:30"}, {Weekday: time.Monday, TimeOfDay: "00:30"}},
			after: utc(2026, time.September, 4, 12, 0),
			want: []time.Time{
				utc(2026, time.September, 5, 4, 30), // Sat 00:30 CLT
				utc(2026, time.September, 6, 4, 0),  // Sun 00:30 does not exist -> 01:00 CLST
				utc(2026, time.September, 7, 3, 30), // Mon 00:30 CLST
			},
		},
	}
	for _, tc := range cases {
		loc := mustLoc(t, tc.zone)
		after := tc.after
		for i, want := range tc.want {
			got, ok := NextSlot(tc.slots, loc, after, nil)
			if !ok || !got.Equal(want) {
				t.Fatalf("%s slot %d: got %v (ok=%v), want %v", tc.zone, i, got, ok, want)
			}
			after = got
		}
	}
}
