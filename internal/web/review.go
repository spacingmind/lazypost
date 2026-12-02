package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/spacingmind/lazypost/internal/core"
	"github.com/spacingmind/lazypost/internal/domain"
)

// Review queue: posts held by the review gate wait here until a human approves
// or rejects them. Approve and reject are POST routes behind the CSRF check.

const (
	reviewPageLimit  = 200 // ListPosts maximum
	reviewBadgeLimit = 99  // the nav badge shows "99+" beyond this
	maxReviewNote    = 1000
)

type reviewTargetView struct {
	ChannelName  string
	NetworkLabel string
	Text         string
	Used         int
	Limit        int
	Over         bool
	ReplyControl string
	MediaCount   int
}

type reviewPostView struct {
	ID        int64
	Targets   []reviewTargetView
	Labels    []domain.Label
	Media     int
	Timing    string // when the post goes out once approved
	CreatedAt time.Time
}

type reviewPageData struct {
	Posts    []reviewPostView
	Truncate bool // more than reviewPageLimit posts are waiting
	Timezone string
}

func (s *Server) registerReview(mux *http.ServeMux) {
	mux.HandleFunc("GET /review", s.reviewPage)
	mux.HandleFunc("POST /review/{id}/approve", s.reviewApprove)
	mux.HandleFunc("POST /review/{id}/reject", s.reviewReject)
	mux.HandleFunc("GET /review/{id}/approve", postOnly)
	mux.HandleFunc("GET /review/{id}/reject", postOnly)
}

// pendingReviewCount feeds the nav badge. A failure hides the badge instead
// of failing the page.
func (s *Server) pendingReviewCount(ctx context.Context) (int, string) {
	if s.Service == nil {
		return 0, ""
	}
	page, err := s.Service.ListPosts(ctx, core.ListPostsFilter{
		Statuses: []domain.PostStatus{domain.PostPendingReview},
		Limit:    reviewBadgeLimit + 1,
	})
	if err != nil {
		s.Logger.Warn("review count unavailable", "error", err)
		return 0, ""
	}
	n := len(page.Posts)
	if n > reviewBadgeLimit {
		return n, strconv.Itoa(reviewBadgeLimit) + "+"
	}
	return n, strconv.Itoa(n)
}

func (s *Server) reviewPage(w http.ResponseWriter, r *http.Request) {
	data := reviewPageData{}
	_, data.Timezone = s.defaultLoc()
	if s.Service != nil {
		page, err := s.Service.ListPosts(r.Context(), core.ListPostsFilter{
			Statuses: []domain.PostStatus{domain.PostPendingReview},
			Limit:    reviewPageLimit,
		})
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		channels, err := s.Service.ListChannels(r.Context())
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		byID := make(map[int64]domain.Channel, len(channels))
		for _, ch := range channels {
			byID[ch.ID] = ch
		}
		data.Truncate = page.NextCursor != ""
		for _, p := range page.Posts {
			data.Posts = append(data.Posts, s.reviewView(p, byID))
		}
	}
	s.render(w, r, http.StatusOK, "review.html", "Review", "review", data)
}

func (s *Server) reviewView(p domain.Post, channels map[int64]domain.Channel) reviewPostView {
	v := reviewPostView{ID: p.ID, Labels: p.Labels, Media: len(p.Media), CreatedAt: p.CreatedAt}
	switch {
	case p.ScheduledAt == nil:
		v.Timing = "No time set"
	case !p.ScheduledAt.After(s.Now()):
		v.Timing = "As soon as it is approved"
	default:
		_, tz := s.defaultLoc()
		v.Timing = "Scheduled for " + fmtTime(p.ScheduledAt, tz)
	}
	for _, t := range p.Targets {
		ch, known := channels[t.ChannelID]
		tv := reviewTargetView{
			ChannelName:  "Channel " + strconv.FormatInt(t.ChannelID, 10),
			NetworkLabel: "",
			Text:         t.EffectiveText(p.BaseText),
			ReplyControl: t.ReplyControl,
			MediaCount:   len(p.Media),
		}
		if known {
			tv.ChannelName = ch.DisplayName
			tv.NetworkLabel = networkDisplayName(ch.Network)
			tv.Used = textLength(ch.Network, tv.Text)
			tv.Limit = domain.Limits(ch.Network).MaxText
			tv.Over = tv.Limit > 0 && tv.Used > tv.Limit
		}
		v.Targets = append(v.Targets, tv)
	}
	return v
}

func (s *Server) reviewID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	if s.Service == nil {
		s.userError(w, r, http.StatusServiceUnavailable, "Review is not available right now.")
		return 0, false
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		s.userError(w, r, http.StatusBadRequest, "Invalid post id.")
		return 0, false
	}
	return id, true
}

// reviewError maps the service errors of approve/reject to user messages.
func (s *Server) reviewError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrNotFound):
		s.userError(w, r, http.StatusNotFound, "That post no longer exists.")
	case errors.Is(err, domain.ErrConflict):
		s.userError(w, r, http.StatusConflict, "That post is no longer waiting for review.")
	default:
		s.serverError(w, r, err)
	}
}

func (s *Server) reviewApprove(w http.ResponseWriter, r *http.Request) {
	id, ok := s.reviewID(w, r)
	if !ok {
		return
	}
	if _, err := s.Service.ApprovePost(r.Context(), id); err != nil {
		s.reviewError(w, r, err)
		return
	}
	s.redirectFlash(w, r, "/review", "ok", "Post "+strconv.FormatInt(id, 10)+" approved.")
}

func (s *Server) reviewReject(w http.ResponseWriter, r *http.Request) {
	id, ok := s.reviewID(w, r)
	if !ok {
		return
	}
	note := strings.TrimSpace(r.FormValue("note"))
	if len([]rune(note)) > maxReviewNote {
		s.userError(w, r, http.StatusUnprocessableEntity, "The note is too long (at most 1000 characters).")
		return
	}
	if _, err := s.Service.RejectPost(r.Context(), id, note); err != nil {
		s.reviewError(w, r, err)
		return
	}
	s.redirectFlash(w, r, "/review", "ok", "Post "+strconv.FormatInt(id, 10)+" rejected.")
}
