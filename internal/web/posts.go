package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spacingmind/lazypost/internal/core"
	"github.com/spacingmind/lazypost/internal/domain"
)

var allPostStatuses = []domain.PostStatus{
	domain.PostDraft,
	domain.PostScheduled,
	domain.PostQueued,
	domain.PostPublishing,
	domain.PostPublished,
	domain.PostPartiallyFailed,
	domain.PostFailed,
	domain.PostCanceled,
	domain.PostPendingReview,
	domain.PostRejected,
}

// requirePost wraps a handler and rejects non-POST methods with 405 Method Not Allowed.
// Necessary because web.go registers a method-less "/" catch-all notFound
// handler, which would otherwise swallow GET requests to POST-only paths as 404.
func requirePost(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		next(w, r)
	}
}

// registerPosts registers the posts list, detail, action, and labels routes.
func (s *Server) registerPosts(mux *http.ServeMux) {
	mux.HandleFunc("GET /posts", s.handlePostsList)
	mux.HandleFunc("GET /posts/{id}", s.handlePostDetail)
	mux.HandleFunc("/posts/{id}/cancel", requirePost(s.handlePostCancel))
	mux.HandleFunc("/posts/{id}/retry", requirePost(s.handlePostRetry))
	mux.HandleFunc("/posts/{id}/delete", requirePost(s.handlePostDelete))
	s.registerLabels(mux)
}

type postTargetView struct {
	ID            int64
	ChannelID     int64
	ChannelName   string
	ChannelHandle string
	NetworkLabel  string
	Status        string
	TextOverride  string
	HasOverride   bool
	Attempts      int
	LastError     string
	ExternalURL   string // non-empty only when https://
	PublishedAt   *time.Time
	NextAttemptAt *time.Time
}

type postRowView struct {
	ID          int64
	Excerpt     string
	Status      string
	ScheduledAt *time.Time
	Targets     []postTargetView
	Labels      []domain.Label
	Editable    bool
	CanCancel   bool
	HasFailed   bool
}

type postsListPageData struct {
	Posts      []postRowView
	Channels   []domain.Channel
	Labels     []domain.Label
	Statuses   []string
	Status     string
	ChannelID  int64
	LabelID    int64
	HasFilter  bool
	NextURL    string
	Timezone   string
	CurrentURL string
}

type postDetailPageData struct {
	ID          int64
	BaseText    string
	Status      string
	ScheduledAt *time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
	Targets     []postTargetView
	Media       []composerMediaView
	Labels      []domain.Label
	Editable    bool
	CanCancel   bool
	HasFailed   bool
	Timezone    string
}

func excerptText(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	var b strings.Builder
	count := 0
	for _, r := range s {
		if count >= maxRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	b.WriteRune('…')
	return b.String()
}

func canCancelPost(p domain.Post) bool {
	for _, t := range p.Targets {
		if t.Status == domain.TargetPending || t.Status == domain.TargetScheduled {
			return true
		}
	}
	return false
}

func hasFailedTarget(p domain.Post) bool {
	for _, t := range p.Targets {
		if t.Status == domain.TargetFailed {
			return true
		}
	}
	return false
}

func isValidPostStatus(raw string) (domain.PostStatus, bool) {
	for _, st := range allPostStatuses {
		if string(st) == raw {
			return st, true
		}
	}
	return "", false
}

func safeExternalHTTPS(raw string) string {
	if strings.HasPrefix(raw, "https://") {
		return raw
	}
	return ""
}

func buildTargetViews(targets []domain.Target, chMap map[int64]domain.Channel) []postTargetView {
	out := make([]postTargetView, 0, len(targets))
	for _, t := range targets {
		name := fmt.Sprintf("Channel #%d", t.ChannelID)
		handle := ""
		netLabel := ""
		if ch, ok := chMap[t.ChannelID]; ok {
			name = ch.DisplayName
			handle = ch.Handle
			netLabel = networkDisplayName(ch.Network)
		}
		ov := ""
		hasOv := false
		if t.TextOverride != nil {
			ov = *t.TextOverride
			hasOv = true
		}
		out = append(out, postTargetView{
			ID:            t.ID,
			ChannelID:     t.ChannelID,
			ChannelName:   name,
			ChannelHandle: handle,
			NetworkLabel:  netLabel,
			Status:        string(t.Status),
			TextOverride:  ov,
			HasOverride:   hasOv,
			Attempts:      t.Attempts,
			LastError:     t.LastError,
			ExternalURL:   safeExternalHTTPS(t.ExternalURL),
			PublishedAt:   t.PublishedAt,
			NextAttemptAt: t.NextAttemptAt,
		})
	}
	return out
}

func (s *Server) handlePostsList(w http.ResponseWriter, r *http.Request) {
	_, tz := s.defaultLoc()
	statuses := make([]string, len(allPostStatuses))
	for i, st := range allPostStatuses {
		statuses[i] = string(st)
	}
	if s.Service == nil {
		s.render(w, r, http.StatusOK, "posts.html", "Posts", "posts", postsListPageData{
			Statuses: statuses,
			Timezone: tz,
		})
		return
	}

	q := r.URL.Query()
	var filter core.ListPostsFilter
	statusParam := strings.TrimSpace(q.Get("status"))
	if statusParam != "" {
		st, ok := isValidPostStatus(statusParam)
		if !ok {
			s.userError(w, r, http.StatusBadRequest, "Unknown status filter.")
			return
		}
		filter.Statuses = []domain.PostStatus{st}
	}
	var channelID int64
	if rawCh := strings.TrimSpace(q.Get("channel")); rawCh != "" {
		id, err := strconv.ParseInt(rawCh, 10, 64)
		if err != nil || id < 0 {
			s.userError(w, r, http.StatusBadRequest, "Invalid channel filter.")
			return
		}
		channelID = id
		filter.ChannelID = id
	}
	var labelID int64
	if rawLbl := strings.TrimSpace(q.Get("label")); rawLbl != "" {
		id, err := strconv.ParseInt(rawLbl, 10, 64)
		if err != nil || id < 0 {
			s.userError(w, r, http.StatusBadRequest, "Invalid label filter.")
			return
		}
		labelID = id
		filter.LabelID = id
	}
	filter.Cursor = strings.TrimSpace(q.Get("cursor"))

	channels, err := s.Service.ListChannels(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	labels, err := s.Service.ListLabels(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	page, err := s.Service.ListPosts(r.Context(), filter)
	if err != nil {
		var ve *domain.ValidationError
		if errors.As(err, &ve) {
			s.userError(w, r, http.StatusBadRequest, ve.Error())
			return
		}
		s.serverError(w, r, err)
		return
	}

	chMap := make(map[int64]domain.Channel, len(channels))
	for _, ch := range channels {
		chMap[ch.ID] = ch
	}

	rows := make([]postRowView, 0, len(page.Posts))
	for _, p := range page.Posts {
		rows = append(rows, postRowView{
			ID:          p.ID,
			Excerpt:     excerptText(p.BaseText, 120),
			Status:      string(p.Status),
			ScheduledAt: p.ScheduledAt,
			Targets:     buildTargetViews(p.Targets, chMap),
			Labels:      p.Labels,
			Editable:    isPostEditable(p),
			CanCancel:   canCancelPost(p),
			HasFailed:   hasFailedTarget(p),
		})
	}

	nextURL := ""
	if page.NextCursor != "" {
		v := url.Values{}
		if statusParam != "" {
			v.Set("status", statusParam)
		}
		if channelID > 0 {
			v.Set("channel", strconv.FormatInt(channelID, 10))
		}
		if labelID > 0 {
			v.Set("label", strconv.FormatInt(labelID, 10))
		}
		v.Set("cursor", page.NextCursor)
		nextURL = "/posts?" + v.Encode()
	}

	currentURL := "/posts"
	if r.URL.RawQuery != "" {
		currentURL += "?" + r.URL.RawQuery
	}

	data := postsListPageData{
		Posts:      rows,
		Channels:   channels,
		Labels:     labels,
		Statuses:   statuses,
		Status:     statusParam,
		ChannelID:  channelID,
		LabelID:    labelID,
		HasFilter:  statusParam != "" || channelID > 0 || labelID > 0,
		NextURL:    nextURL,
		Timezone:   tz,
		CurrentURL: currentURL,
	}
	s.render(w, r, http.StatusOK, "posts.html", "Posts", "posts", data)
}

func (s *Server) handlePostDetail(w http.ResponseWriter, r *http.Request) {
	if s.Service == nil {
		s.notFound(w, r)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		s.notFound(w, r)
		return
	}
	post, err := s.Service.GetPost(r.Context(), id)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			s.notFound(w, r)
			return
		}
		s.serverError(w, r, err)
		return
	}
	channels, err := s.Service.ListChannels(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	chMap := make(map[int64]domain.Channel, len(channels))
	for _, ch := range channels {
		chMap[ch.ID] = ch
	}

	mediaViews := make([]composerMediaView, 0, len(post.Media))
	for _, m := range post.Media {
		mediaViews = append(mediaViews, composerMediaView{
			ID:           m.ID,
			OriginalName: m.OriginalName,
			SizeLabel:    formatBytes(m.Size),
			Width:        m.Width,
			Height:       m.Height,
			Mime:         m.Mime,
		})
	}

	_, tz := s.defaultLoc()
	data := postDetailPageData{
		ID:          post.ID,
		BaseText:    post.BaseText,
		Status:      string(post.Status),
		ScheduledAt: post.ScheduledAt,
		CreatedAt:   post.CreatedAt,
		UpdatedAt:   post.UpdatedAt,
		Targets:     buildTargetViews(post.Targets, chMap),
		Media:       mediaViews,
		Labels:      post.Labels,
		Editable:    isPostEditable(post),
		CanCancel:   canCancelPost(post),
		HasFailed:   hasFailedTarget(post),
		Timezone:    tz,
	}
	s.render(w, r, http.StatusOK, "post.html", fmt.Sprintf("Post #%d", post.ID), "posts", data)
}

func safeReturnPath(raw, fallback string) string {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "/posts") && !strings.HasPrefix(raw, "//") {
		return raw
	}
	return fallback
}

func (s *Server) handlePostCancel(w http.ResponseWriter, r *http.Request) {
	if s.Service == nil {
		s.serverError(w, r, errors.New("service not configured"))
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		s.redirectFlash(w, r, "/posts", "error", "Invalid post ID.")
		return
	}
	dest := safeReturnPath(r.FormValue("return_to"), fmt.Sprintf("/posts/%d", id))
	if _, err := s.Service.CancelPost(r.Context(), id); err != nil {
		s.handlePostActionError(w, r, dest, err, "Could not cancel post.")
		return
	}
	s.redirectFlash(w, r, dest, "ok", "Post canceled.")
}

func (s *Server) handlePostRetry(w http.ResponseWriter, r *http.Request) {
	if s.Service == nil {
		s.serverError(w, r, errors.New("service not configured"))
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		s.redirectFlash(w, r, "/posts", "error", "Invalid post ID.")
		return
	}
	dest := safeReturnPath(r.FormValue("return_to"), fmt.Sprintf("/posts/%d", id))
	if _, err := s.Service.RetryFailedTargets(r.Context(), id); err != nil {
		s.handlePostActionError(w, r, dest, err, "Could not retry failed targets.")
		return
	}
	s.redirectFlash(w, r, dest, "ok", "Failed targets queued for retry.")
}

func (s *Server) handlePostDelete(w http.ResponseWriter, r *http.Request) {
	if s.Service == nil {
		s.serverError(w, r, errors.New("service not configured"))
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		s.redirectFlash(w, r, "/posts", "error", "Invalid post ID.")
		return
	}
	dest := safeReturnPath(r.FormValue("return_to"), "/posts")
	if err := s.Service.DeletePost(r.Context(), id); err != nil {
		s.handlePostActionError(w, r, dest, err, "Could not delete post.")
		return
	}
	s.redirectFlash(w, r, "/posts", "ok", "Post deleted.")
}

func (s *Server) handlePostActionError(w http.ResponseWriter, r *http.Request, dest string, err error, fallback string) {
	if errors.Is(err, domain.ErrConflict) {
		s.redirectFlash(w, r, dest, "error", "Action not allowed in the post's current state.")
		return
	}
	if errors.Is(err, domain.ErrNotFound) {
		s.redirectFlash(w, r, "/posts", "error", "Post not found.")
		return
	}
	var ve *domain.ValidationError
	if errors.As(err, &ve) {
		s.redirectFlash(w, r, dest, "error", ve.Error())
		return
	}
	s.Logger.Error("post action failed", "path", r.URL.Path, "error", err)
	s.redirectFlash(w, r, dest, "error", fallback)
}
