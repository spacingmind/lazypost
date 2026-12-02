package web

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/config"
	"github.com/spacingmind/lazypost/internal/core"
	"github.com/spacingmind/lazypost/internal/domain"
)

func TestCalendarMonthGrouping(t *testing.T) {
	saigon, err := time.LoadLocation("Asia/Ho_Chi_Minh")
	if err != nil {
		t.Fatal(err)
	}
	newYork, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}

	// 2024-02-28 20:00 UTC is 2024-02-29 03:00 in Asia/Ho_Chi_Minh (leap day!)
	leapUTC := time.Date(2024, 2, 28, 20, 0, 0, 0, time.UTC)
	// 2026-06-01 02:30 UTC is 2026-05-31 22:30 in America/New_York (previous month, visible in Monday-first June 2026? June 1, 2026 is Monday, so let's test a month that starts mid-week!)
	// 2026-04-01 is Wednesday -> grid starts Mon 2026-03-30, ends Sun 2026-05-03.
	// 2026-04-01 02:00 UTC is 2026-03-31 22:00 in America/New_York (adjacent month day 31!).
	nyBoundaryUTC := time.Date(2026, 4, 1, 2, 0, 0, 0, time.UTC)

	tests := []struct {
		name           string
		year           int
		month          time.Month
		loc            *time.Location
		posts          []domain.Post
		wantWeeks      int
		wantFirstISO   string
		wantLastISO    string
		wantDayISO     string
		wantInMonth    bool
		wantChipTime   string
		wantChipPostID int64
	}{
		{
			name:  "leap february 2024 in Asia/Ho_Chi_Minh crosses midnight onto Feb 29",
			year:  2024,
			month: time.February,
			loc:   saigon,
			posts: []domain.Post{
				{ID: 42, Status: domain.PostScheduled, BaseText: "Leap day post", ScheduledAt: &leapUTC},
			},
			wantWeeks:      5,
			wantFirstISO:   "2024-01-29", // Monday before Thu Feb 1, 2024
			wantLastISO:    "2024-03-03", // Sunday after Thu Feb 29, 2024
			wantDayISO:     "2024-02-29",
			wantInMonth:    true,
			wantChipTime:   "03:00",
			wantChipPostID: 42,
		},
		{
			name:  "april 2026 in America/New_York crosses UTC midnight back to March 31",
			year:  2026,
			month: time.April,
			loc:   newYork,
			posts: []domain.Post{
				{ID: 7, Status: domain.PostQueued, BaseText: "Late evening NY", ScheduledAt: &nyBoundaryUTC},
			},
			wantWeeks:      5,
			wantFirstISO:   "2026-03-30", // Monday before Wed Apr 1, 2026
			wantLastISO:    "2026-05-03", // Sunday after Thu Apr 30, 2026
			wantDayISO:     "2026-03-31",
			wantInMonth:    false,
			wantChipTime:   "22:00",
			wantChipPostID: 7,
		},
		{
			name:         "june 2026 starts on Monday",
			year:         2026,
			month:        time.June,
			loc:          time.UTC,
			posts:        nil,
			wantWeeks:    5,
			wantFirstISO: "2026-06-01",
			wantLastISO:  "2026-07-05",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			weeks := buildMonthGrid(tc.year, tc.month, tc.loc, tc.posts)
			if len(weeks) != tc.wantWeeks {
				t.Fatalf("weeks = %d, want %d", len(weeks), tc.wantWeeks)
			}
			first := weeks[0].Days[0]
			last := weeks[len(weeks)-1].Days[6]
			if first.Date.Weekday() != time.Monday {
				t.Errorf("first cell weekday = %v, want Monday", first.Date.Weekday())
			}
			if last.Date.Weekday() != time.Sunday {
				t.Errorf("last cell weekday = %v, want Sunday", last.Date.Weekday())
			}
			if first.DateISO != tc.wantFirstISO {
				t.Errorf("first date = %s, want %s", first.DateISO, tc.wantFirstISO)
			}
			if last.DateISO != tc.wantLastISO {
				t.Errorf("last date = %s, want %s", last.DateISO, tc.wantLastISO)
			}
			if tc.wantDayISO != "" {
				found := false
				for _, w := range weeks {
					for _, d := range w.Days {
						if d.DateISO == tc.wantDayISO {
							found = true
							if d.InMonth != tc.wantInMonth {
								t.Errorf("day %s InMonth = %v, want %v", d.DateISO, d.InMonth, tc.wantInMonth)
							}
							if len(d.Posts) != 1 || d.Posts[0].PostID != tc.wantChipPostID || d.Posts[0].Time != tc.wantChipTime {
								t.Errorf("day %s posts = %+v, want post %d at %s", d.DateISO, d.Posts, tc.wantChipPostID, tc.wantChipTime)
							}
						}
					}
				}
				if !found {
					t.Fatalf("did not find day %s in grid", tc.wantDayISO)
				}
			}
		})
	}
}

func TestCalendarPage(t *testing.T) {
	fixedNow := time.Date(2030, 5, 10, 12, 0, 0, 0, time.UTC)
	env := newPostsEnv(t, func(c *config.Config) {
		c.DefaultTZ = "Asia/Ho_Chi_Minh"
	}, func() time.Time { return fixedNow })
	xCh := env.seedChannel(t, domain.NetworkX, "X Main", "x-main", domain.ChannelConnected)

	// Schedule a post on 2030-05-15 09:00 UTC -> 16:00 in Asia/Ho_Chi_Minh.
	sched := time.Date(2030, 5, 15, 9, 0, 0, 0, time.UTC)
	post, err := env.eng.CreatePost(context.Background(), core.CreatePostInput{
		Text:        "May launch announcement",
		Targets:     []core.TargetInput{{ChannelID: xCh.ID}},
		Mode:        core.ModeSchedule,
		ScheduledAt: &sched,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Default month uses Deps.Now -> May 2030.
	resp, body := get(t, env.srv, "/calendar")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /calendar status %d", resp.StatusCode)
	}
	for _, want := range []string{
		"May 2030",
		"month=2030-04",
		"month=2030-06",
		"May launch announcement",
		"16:00",
		"/posts/" + strconv.FormatInt(post.ID, 10),
	} {
		if !strings.Contains(body, want) {
			t.Errorf("calendar missing %q", want)
		}
	}

	// Bad month param -> 400 user error.
	for _, bad := range []string{"2030-13", "not-a-month", "2030-5", "2030-05-01"} {
		badResp, _ := get(t, env.srv, "/calendar?month="+bad)
		if badResp.StatusCode != http.StatusBadRequest {
			t.Errorf("GET /calendar?month=%s = %d, want 400", bad, badResp.StatusCode)
		}
	}
}
