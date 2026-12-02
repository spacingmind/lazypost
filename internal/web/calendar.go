package web

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/spacingmind/lazypost/internal/core"
	"github.com/spacingmind/lazypost/internal/domain"
)

// registerCalendar registers the calendar routes.
func (s *Server) registerCalendar(mux *http.ServeMux) {
	mux.HandleFunc("GET /calendar", s.handleCalendar)
}

type calendarChip struct {
	PostID      int64
	Time        string
	Status      string
	StatusClass string
	Label       string
}

type calendarDay struct {
	Date      time.Time
	Day       int
	DateISO   string
	DateLabel string
	InMonth   bool
	IsToday   bool
	Posts     []calendarChip
}

type week struct {
	Days [7]calendarDay
}

type calendarPageData struct {
	MonthLabel string
	PrevMonth  string
	NextMonth  string
	TodayMonth string
	Timezone   string
	Weeks      []week
	ListDays   []calendarDay // non-empty days for narrow-screen fallback
}

// buildMonthGrid builds a Monday-first month grid for (year, month) in loc and
// groups posts into their local calendar day. Posts without a ScheduledAt are
// ignored.
func buildMonthGrid(year int, month time.Month, loc *time.Location, posts []domain.Post) []week {
	if loc == nil {
		loc = time.UTC
	}
	start, end := monthGridRange(year, month, loc)

	type datedPost struct {
		at   time.Time
		post domain.Post
	}
	byDay := map[string][]datedPost{}
	for _, p := range posts {
		if p.ScheduledAt == nil {
			continue
		}
		local := p.ScheduledAt.In(loc)
		key := local.Format("2006-01-02")
		byDay[key] = append(byDay[key], datedPost{at: local, post: p})
	}
	for k := range byDay {
		s := byDay[k]
		sort.Slice(s, func(i, j int) bool {
			if !s[i].at.Equal(s[j].at) {
				return s[i].at.Before(s[j].at)
			}
			return s[i].post.ID < s[j].post.ID
		})
	}

	var weeks []week
	for cur := start; !cur.After(end); cur = cur.AddDate(0, 0, 7) {
		var w week
		for i := range 7 {
			d := cur.AddDate(0, 0, i)
			key := d.Format("2006-01-02")
			var chips []calendarChip
			for _, dp := range byDay[key] {
				label := excerptText(dp.post.BaseText, 32)
				if label == "" {
					label = "(no text)"
				}
				chips = append(chips, calendarChip{
					PostID:      dp.post.ID,
					Time:        dp.at.Format("15:04"),
					Status:      string(dp.post.Status),
					StatusClass: statusClass(string(dp.post.Status)),
					Label:       label,
				})
			}
			w.Days[i] = calendarDay{
				Date:      d,
				Day:       d.Day(),
				DateISO:   key,
				DateLabel: d.Format("Mon 2 Jan"),
				InMonth:   d.Year() == year && d.Month() == month,
				Posts:     chips,
			}
		}
		weeks = append(weeks, w)
	}
	return weeks
}

// monthGridRange returns the inclusive Monday start and Sunday end (midnight
// in loc) of the visible month grid.
func monthGridRange(year int, month time.Month, loc *time.Location) (start, end time.Time) {
	first := time.Date(year, month, 1, 0, 0, 0, 0, loc)
	startOffset := (int(first.Weekday()) + 6) % 7 // Mon=0 .. Sun=6
	start = first.AddDate(0, 0, -startOffset)

	last := first.AddDate(0, 1, -1)
	endOffset := (7 - int(last.Weekday())) % 7 // Sun=0, Mon=6 .. Sat=1
	end = last.AddDate(0, 0, endOffset)
	return start, end
}

func parseMonthParam(raw string) (int, time.Month, error) {
	if len(raw) != 7 || raw[4] != '-' {
		return 0, 0, fmt.Errorf("invalid month %q", raw)
	}
	t, err := time.Parse("2006-01", raw)
	if err != nil {
		return 0, 0, err
	}
	return t.Year(), t.Month(), nil
}

func (s *Server) handleCalendar(w http.ResponseWriter, r *http.Request) {
	loc, tz := s.defaultLoc()
	nowLocal := s.Now().In(loc)
	year, month := nowLocal.Year(), nowLocal.Month()

	if raw := strings.TrimSpace(r.URL.Query().Get("month")); raw != "" {
		y, m, err := parseMonthParam(raw)
		if err != nil {
			s.userError(w, r, http.StatusBadRequest, "Invalid month parameter. Expected YYYY-MM.")
			return
		}
		year, month = y, m
	}

	var posts []domain.Post
	if s.Service != nil {
		start, end := monthGridRange(year, month, loc)
		fromUTC := start.UTC()
		toUTC := end.AddDate(0, 0, 1).Add(-time.Second).UTC()
		cursor := ""
		const maxPages = 5
		for range maxPages {
			page, err := s.Service.ListPosts(r.Context(), core.ListPostsFilter{
				From:   &fromUTC,
				To:     &toUTC,
				Limit:  200,
				Cursor: cursor,
			})
			if err != nil {
				s.serverError(w, r, err)
				return
			}
			posts = append(posts, page.Posts...)
			if page.NextCursor == "" {
				break
			}
			cursor = page.NextCursor
		}
	}

	weeks := buildMonthGrid(year, month, loc, posts)
	todayISO := nowLocal.Format("2006-01-02")
	var listDays []calendarDay
	for wi := range weeks {
		for di := range weeks[wi].Days {
			if weeks[wi].Days[di].DateISO == todayISO {
				weeks[wi].Days[di].IsToday = true
			}
			if len(weeks[wi].Days[di].Posts) > 0 {
				listDays = append(listDays, weeks[wi].Days[di])
			}
		}
	}

	cur := time.Date(year, month, 1, 0, 0, 0, 0, loc)
	data := calendarPageData{
		MonthLabel: cur.Format("January 2006"),
		PrevMonth:  cur.AddDate(0, -1, 0).Format("2006-01"),
		NextMonth:  cur.AddDate(0, 1, 0).Format("2006-01"),
		TodayMonth: nowLocal.Format("2006-01"),
		Timezone:   tz,
		Weeks:      weeks,
		ListDays:   listDays,
	}
	s.render(w, r, http.StatusOK, "calendar.html", "Calendar · "+data.MonthLabel, "calendar", data)
}
