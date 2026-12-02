package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spacingmind/lazypost/internal/core"
	"github.com/spacingmind/lazypost/internal/domain"
)

// registerComposer registers the composer and media routes.
func (s *Server) registerComposer(mux *http.ServeMux) {
	mux.HandleFunc("GET /compose", s.handleComposeGet)
	mux.HandleFunc("POST /compose", s.handleComposePost)
	mux.HandleFunc("/compose/preview", requirePost(s.handleComposePreview))
	mux.HandleFunc("/compose/media", requirePost(s.handleComposeMediaUpload))
	mux.HandleFunc("GET /media/{id}/file", s.handleMediaFile)
}

type composerChannelView struct {
	ID           int64
	DisplayName  string
	Handle       string
	Network      string
	NetworkLabel string
	AvatarURL    string
	Initials     string
	Connected    bool
	Status       string
	StatusHint   string
	Selected     bool
	OverrideText string
	OpenOverride bool
	Errors       []string
	// Threads only: the optional reply_control select.
	IsThreads    bool
	ReplyControl string
}

type composerLabelView struct {
	ID       int64
	Name     string
	Color    string
	Selected bool
}

type composerMediaView struct {
	ID           int64
	OriginalName string
	SizeLabel    string
	Width        int
	Height       int
	Mime         string
	Error        string
}

type composerPreviewChannel struct {
	ChannelID    int64
	DisplayName  string
	NetworkLabel string
	Used         int
	Limit        int
	MediaCount   int
	MaxImages    int
	RequiresImg  bool
	Invalid      bool
	Messages     []string
}

type composerPreviewView struct {
	Channels []composerPreviewChannel
}

type composerPageData struct {
	EditID         int64
	EditPending    bool // the post being edited is waiting for review
	BaseText       string
	Channels       []composerChannelView
	Labels         []composerLabelView
	Media          []composerMediaView
	ScheduledLocal string
	Timezone       string
	Preview        composerPreviewView
	TargetsError   string
	ScheduledError string
	MediaErrors    []string
	LabelsError    string
	SummaryErrors  []string
}

type mediaUploadErrorView struct {
	Message string
}

func (s *Server) defaultLoc() (*time.Location, string) {
	tz := "UTC"
	if s.Cfg != nil && s.Cfg.DefaultTZ != "" {
		tz = s.Cfg.DefaultTZ
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.UTC, "UTC"
	}
	return loc, tz
}

func networkDisplayName(n domain.Network) string {
	switch n {
	case domain.NetworkX:
		return "X"
	case domain.NetworkInstagram:
		return "Instagram"
	case domain.NetworkFacebookPage:
		return "Facebook Page"
	case domain.NetworkThreads:
		return "Threads"
	default:
		return string(n)
	}
}

func channelInitials(name string) string {
	parts := strings.Fields(strings.TrimSpace(name))
	if len(parts) == 0 {
		return "?"
	}
	r1, _ := utf8.DecodeRuneInString(parts[0])
	if len(parts) == 1 {
		return strings.ToUpper(string(r1))
	}
	r2, _ := utf8.DecodeRuneInString(parts[1])
	return strings.ToUpper(string(r1) + string(r2))
}

func formatBytes(n int64) string {
	const (
		kb = 1024
		mb = 1024 * kb
	)
	switch {
	case n >= mb:
		return fmt.Sprintf("%.1f MB", float64(n)/float64(mb))
	case n >= kb:
		return fmt.Sprintf("%.1f KB", float64(n)/float64(kb))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func isPostEditable(p domain.Post) bool {
	if p.Status == domain.PostPublished || p.Status == domain.PostPublishing {
		return false
	}
	for _, t := range p.Targets {
		if t.Status == domain.TargetPublished || t.Status == domain.TargetPublishing {
			return false
		}
	}
	return true
}

func (s *Server) handleComposeGet(w http.ResponseWriter, r *http.Request) {
	loc, tz := s.defaultLoc()
	if s.Service == nil {
		s.render(w, r, http.StatusOK, "compose.html", "Compose", "compose", composerPageData{Timezone: tz})
		return
	}

	var (
		editID         int64
		baseText       string
		selectedCh     = map[int64]bool{}
		overrides      = map[int64]string{}
		replyControls  = map[int64]string{}
		selectedLabels = map[int64]bool{}
		mediaList      []domain.Media
		editPending    bool
		scheduledLocal string
	)

	if rawEdit := strings.TrimSpace(r.URL.Query().Get("edit")); rawEdit != "" {
		id, err := strconv.ParseInt(rawEdit, 10, 64)
		if err != nil || id <= 0 {
			s.userError(w, r, http.StatusBadRequest, "Invalid post ID.")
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
		if !isPostEditable(post) {
			s.userError(w, r, http.StatusConflict, "Published posts cannot be edited.")
			return
		}
		editID = post.ID
		editPending = post.Status == domain.PostPendingReview
		baseText = post.BaseText
		for _, t := range post.Targets {
			selectedCh[t.ChannelID] = true
			replyControls[t.ChannelID] = t.ReplyControl
			if t.TextOverride != nil {
				overrides[t.ChannelID] = *t.TextOverride
			}
		}
		for _, l := range post.Labels {
			selectedLabels[l.ID] = true
		}
		mediaList = post.Media
		if post.ScheduledAt != nil {
			scheduledLocal = post.ScheduledAt.In(loc).Format("2006-01-02T15:04")
		}
	}

	data, err := s.buildComposerData(r.Context(), editID, baseText, selectedCh, overrides, replyControls, selectedLabels, mediaList, scheduledLocal, tz, nil, nil)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	data.EditPending = editPending
	title := "Compose"
	if editID > 0 {
		title = "Edit post"
	}
	s.render(w, r, http.StatusOK, "compose.html", title, "compose", data)
}

func (s *Server) handleComposePost(w http.ResponseWriter, r *http.Request) {
	if s.Service == nil {
		s.serverError(w, r, errors.New("service not configured"))
		return
	}
	if err := r.ParseForm(); err != nil {
		s.userError(w, r, http.StatusBadRequest, "Could not read form submission.")
		return
	}

	loc, tz := s.defaultLoc()
	baseText := r.FormValue("text")
	scheduledLocal := strings.TrimSpace(r.FormValue("scheduled_at"))
	action := strings.TrimSpace(r.FormValue("action"))

	var editID int64
	if rawEdit := strings.TrimSpace(r.FormValue("edit_id")); rawEdit != "" {
		id, err := strconv.ParseInt(rawEdit, 10, 64)
		if err != nil || id <= 0 {
			s.userError(w, r, http.StatusBadRequest, "Invalid post ID.")
			return
		}
		editID = id
	}

	selectedCh := map[int64]bool{}
	overrides := map[int64]string{}
	replyControls := map[int64]string{}
	var targetInputs []core.TargetInput
	var targetChannelIDs []int64
	for _, rawID := range r.Form["channel_ids"] {
		cid, err := strconv.ParseInt(strings.TrimSpace(rawID), 10, 64)
		if err != nil || cid <= 0 {
			continue
		}
		selectedCh[cid] = true
		ov := r.FormValue("override_" + strconv.FormatInt(cid, 10))
		overrides[cid] = ov
		var ovPtr *string
		if ov != "" {
			v := ov
			ovPtr = &v
		}
		rc := strings.TrimSpace(r.FormValue("reply_control_" + strconv.FormatInt(cid, 10)))
		replyControls[cid] = rc
		targetInputs = append(targetInputs, core.TargetInput{ChannelID: cid, Text: ovPtr, ReplyControl: rc})
		targetChannelIDs = append(targetChannelIDs, cid)
	}

	var mediaIDs []int64
	for _, rawID := range r.Form["media_ids"] {
		mid, err := strconv.ParseInt(strings.TrimSpace(rawID), 10, 64)
		if err != nil || mid <= 0 {
			continue
		}
		mediaIDs = append(mediaIDs, mid)
	}

	selectedLabels := map[int64]bool{}
	var labelIDs []int64
	for _, rawID := range r.Form["label_ids"] {
		lid, err := strconv.ParseInt(strings.TrimSpace(rawID), 10, 64)
		if err != nil || lid <= 0 {
			continue
		}
		selectedLabels[lid] = true
		labelIDs = append(labelIDs, lid)
	}

	var mode core.PostMode
	keepMode := false // save edits without changing the mode (post waiting for review)
	approveAfter := false
	switch action {
	case "save", "save_approve":
		approveAfter = action == "save_approve"
		if editID <= 0 {
			s.renderComposeValidationError(w, r, editID, baseText, selectedCh, overrides, replyControls, selectedLabels, mediaIDs, scheduledLocal, tz, targetChannelIDs,
				domain.NewValidationError("mode", "choose an action: publish now, schedule, add to queue, or save draft"))
			return
		}
		keepMode = true
	case "now":
		mode = core.ModeNow
	case "schedule":
		mode = core.ModeSchedule
	case "queue":
		mode = core.ModeQueue
	case "draft":
		mode = core.ModeDraft
	default:
		s.renderComposeValidationError(w, r, editID, baseText, selectedCh, overrides, replyControls, selectedLabels, mediaIDs, scheduledLocal, tz, targetChannelIDs,
			domain.NewValidationError("mode", "choose an action: publish now, schedule, add to queue, or save draft"))
		return
	}

	var scheduledAt *time.Time
	if mode == core.ModeSchedule && scheduledLocal != "" {
		parsed, err := parseLocalDateTime(scheduledLocal, loc)
		if err != nil {
			s.renderComposeValidationError(w, r, editID, baseText, selectedCh, overrides, replyControls, selectedLabels, mediaIDs, scheduledLocal, tz, targetChannelIDs,
				domain.NewValidationError("scheduled_at", "enter a valid date and time"))
			return
		}
		utc := parsed.UTC()
		scheduledAt = &utc
	}

	var (
		post domain.Post
		err  error
	)
	if editID > 0 {
		tCopy := targetInputs
		mCopy := mediaIDs
		lCopy := labelIDs
		var modePtr *core.PostMode
		if !keepMode {
			modeCopy := mode
			modePtr = &modeCopy
		}
		post, err = s.Service.UpdatePost(r.Context(), editID, core.UpdatePostInput{
			Text:        &baseText,
			Targets:     &tCopy,
			MediaIDs:    &mCopy,
			LabelIDs:    &lCopy,
			Mode:        modePtr,
			ScheduledAt: scheduledAt,
		})
	} else {
		post, err = s.Service.CreatePost(r.Context(), core.CreatePostInput{
			Text:        baseText,
			Targets:     targetInputs,
			MediaIDs:    mediaIDs,
			LabelIDs:    labelIDs,
			Mode:        mode,
			ScheduledAt: scheduledAt,
		})
	}

	if err != nil {
		var ve *domain.ValidationError
		if errors.As(err, &ve) {
			s.renderComposeValidationError(w, r, editID, baseText, selectedCh, overrides, replyControls, selectedLabels, mediaIDs, scheduledLocal, tz, targetChannelIDs, ve)
			return
		}
		if errors.Is(err, domain.ErrConflict) {
			s.userError(w, r, http.StatusConflict, "Published posts cannot be edited.")
			return
		}
		if errors.Is(err, domain.ErrNotFound) {
			s.notFound(w, r)
			return
		}
		s.serverError(w, r, err)
		return
	}

	if approveAfter {
		// Edit then approve: the edit is saved first; approval keeps the
		// requested mode and timing.
		if _, err := s.Service.ApprovePost(r.Context(), post.ID); err != nil {
			s.reviewError(w, r, err)
			return
		}
		s.redirectFlash(w, r, "/review", "ok", "Post "+strconv.FormatInt(post.ID, 10)+" saved and approved.")
		return
	}
	s.redirectFlash(w, r, fmt.Sprintf("/posts/%d", post.ID), "ok", flashForAction(mode, editID > 0))
}

func flashForAction(mode core.PostMode, isEdit bool) string {
	if isEdit {
		return "Post updated."
	}
	switch mode {
	case core.ModeDraft:
		return "Draft saved."
	case core.ModeSchedule:
		return "Post scheduled."
	case core.ModeQueue:
		return "Post added to queue."
	case core.ModeNow:
		return "Post queued to publish now."
	default:
		return "Post saved."
	}
}

func parseLocalDateTime(raw string, loc *time.Location) (time.Time, error) {
	for _, layout := range []string{"2006-01-02T15:04", "2006-01-02T15:04:05"} {
		if t, err := time.ParseInLocation(layout, raw, loc); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid datetime %q", raw)
}

func (s *Server) renderComposeValidationError(
	w http.ResponseWriter, r *http.Request,
	editID int64, baseText string,
	selectedCh map[int64]bool, overrides, replyControls map[int64]string, selectedLabels map[int64]bool,
	mediaIDs []int64, scheduledLocal, tz string,
	targetChannelIDs []int64, ve *domain.ValidationError,
) {
	mediaList := s.loadMediaByIDs(r.Context(), mediaIDs)
	data, err := s.buildComposerData(r.Context(), editID, baseText, selectedCh, overrides, replyControls, selectedLabels, mediaList, scheduledLocal, tz, targetChannelIDs, ve)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	title := "Compose"
	if editID > 0 {
		title = "Edit post"
	}
	s.render(w, r, http.StatusUnprocessableEntity, "compose.html", title, "compose", data)
}

func (s *Server) loadMediaByIDs(ctx context.Context, ids []int64) []domain.Media {
	var out []domain.Media
	for _, id := range ids {
		m, err := s.Service.GetMedia(ctx, id)
		if err == nil {
			out = append(out, m)
		}
	}
	return out
}

func (s *Server) buildComposerData(
	ctx context.Context,
	editID int64,
	baseText string,
	selectedCh map[int64]bool,
	overrides map[int64]string,
	replyControls map[int64]string,
	selectedLabels map[int64]bool,
	mediaList []domain.Media,
	scheduledLocal, tz string,
	targetChannelIDs []int64,
	ve *domain.ValidationError,
) (composerPageData, error) {
	channels, err := s.Service.ListChannels(ctx)
	if err != nil {
		return composerPageData{}, err
	}
	labels, err := s.Service.ListLabels(ctx)
	if err != nil {
		return composerPageData{}, err
	}

	data := composerPageData{
		EditID:         editID,
		BaseText:       baseText,
		ScheduledLocal: scheduledLocal,
		Timezone:       tz,
	}

	channelErrs := map[int64][]string{}
	mediaItemErrs := map[int]string{}
	if ve != nil {
		mapValidationErrors(ve.Fields, targetChannelIDs, &data, channelErrs, mediaItemErrs)
	}

	var selectedChannels []domain.Channel
	for _, ch := range channels {
		connected := ch.Status == domain.ChannelConnected
		hint := ""
		switch ch.Status {
		case domain.ChannelNeedsReauth:
			hint = "Needs re-authorization — reconnect in Channels"
		case domain.ChannelDisconnected:
			hint = "Disconnected — reconnect in Channels"
		}
		ov := overrides[ch.ID]
		errs := channelErrs[ch.ID]
		sel := connected && selectedCh[ch.ID]
		if sel {
			selectedChannels = append(selectedChannels, ch)
		}
		data.Channels = append(data.Channels, composerChannelView{
			ID:           ch.ID,
			DisplayName:  ch.DisplayName,
			Handle:       ch.Handle,
			Network:      string(ch.Network),
			NetworkLabel: networkDisplayName(ch.Network),
			AvatarURL:    safeAvatarURL(ch.AvatarURL),
			Initials:     channelInitials(ch.DisplayName),
			Connected:    connected,
			Status:       string(ch.Status),
			StatusHint:   hint,
			Selected:     sel,
			OverrideText: ov,
			OpenOverride: ov != "" || len(errs) > 0,
			Errors:       errs,
			IsThreads:    ch.Network == domain.NetworkThreads,
			ReplyControl: replyControls[ch.ID],
		})
	}

	for _, l := range labels {
		data.Labels = append(data.Labels, composerLabelView{
			ID:       l.ID,
			Name:     l.Name,
			Color:    l.Color,
			Selected: selectedLabels[l.ID],
		})
	}

	for i, m := range mediaList {
		data.Media = append(data.Media, composerMediaView{
			ID:           m.ID,
			OriginalName: m.OriginalName,
			SizeLabel:    formatBytes(m.Size),
			Width:        m.Width,
			Height:       m.Height,
			Mime:         m.Mime,
			Error:        mediaItemErrs[i],
		})
	}

	data.Preview = buildPreview(selectedChannels, baseText, overrides, mediaList)
	return data, nil
}

func mapValidationErrors(
	fields map[string]string,
	targetChannelIDs []int64,
	data *composerPageData,
	channelErrs map[int64][]string,
	mediaItemErrs map[int]string,
) {
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		msg := fields[k]
		switch {
		case k == "targets":
			data.TargetsError = msg
		case k == "scheduled_at":
			data.ScheduledError = msg
		case k == "media" || k == "media_ids":
			data.MediaErrors = append(data.MediaErrors, msg)
		case strings.HasPrefix(k, "media_ids["):
			if idx, ok := parseBracketIndex(k, "media_ids["); ok {
				mediaItemErrs[idx] = msg
			} else {
				data.MediaErrors = append(data.MediaErrors, msg)
			}
		case strings.HasPrefix(k, "label_ids["):
			data.LabelsError = msg
		case strings.HasPrefix(k, "targets["):
			if idx, rest, ok := parseTargetField(k); ok && idx >= 0 && idx < len(targetChannelIDs) {
				cid := targetChannelIDs[idx]
				channelErrs[cid] = append(channelErrs[cid], msg)
				if rest == "media" || strings.HasPrefix(rest, "media[") {
					data.MediaErrors = append(data.MediaErrors, msg)
				}
			} else {
				data.SummaryErrors = append(data.SummaryErrors, fmt.Sprintf("%s: %s", k, msg))
			}
		default:
			data.SummaryErrors = append(data.SummaryErrors, fmt.Sprintf("%s: %s", k, msg))
		}
	}
}

func parseBracketIndex(field, prefix string) (int, bool) {
	s := strings.TrimPrefix(field, prefix)
	end := strings.IndexByte(s, ']')
	if end < 0 {
		return 0, false
	}
	idx, err := strconv.Atoi(s[:end])
	if err != nil || idx < 0 {
		return 0, false
	}
	return idx, true
}

func parseTargetField(field string) (int, string, bool) {
	s := strings.TrimPrefix(field, "targets[")
	end := strings.IndexByte(s, ']')
	if end < 0 {
		return 0, "", false
	}
	idx, err := strconv.Atoi(s[:end])
	if err != nil || idx < 0 {
		return 0, "", false
	}
	rest := strings.TrimPrefix(s[end+1:], ".")
	return idx, rest, true
}

func buildPreview(channels []domain.Channel, baseText string, overrides map[int64]string, media []domain.Media) composerPreviewView {
	out := composerPreviewView{}
	for _, ch := range channels {
		text := baseText
		if ov := overrides[ch.ID]; ov != "" {
			text = ov
		}
		lim := domain.Limits(ch.Network)
		used := textLength(ch.Network, text)
		errs := domain.ValidateForNetwork(ch.Network, text, media)
		keys := make([]string, 0, len(errs))
		for k := range errs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		msgs := make([]string, 0, len(keys))
		for _, k := range keys {
			msgs = append(msgs, errs[k])
		}
		out.Channels = append(out.Channels, composerPreviewChannel{
			ChannelID:    ch.ID,
			DisplayName:  ch.DisplayName,
			NetworkLabel: networkDisplayName(ch.Network),
			Used:         used,
			Limit:        lim.MaxText,
			MediaCount:   len(media),
			MaxImages:    lim.MaxImages,
			RequiresImg:  ch.Network == domain.NetworkInstagram,
			Invalid:      len(msgs) > 0,
			Messages:     msgs,
		})
	}
	return out
}

func (s *Server) handleComposePreview(w http.ResponseWriter, r *http.Request) {
	if s.Service == nil {
		s.renderFragment(w, http.StatusOK, "compose_preview", composerPreviewView{})
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderFragment(w, http.StatusOK, "compose_preview", composerPreviewView{})
		return
	}
	baseText := r.FormValue("text")
	channels, err := s.Service.ListChannels(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	byID := make(map[int64]domain.Channel, len(channels))
	for _, ch := range channels {
		if ch.Status == domain.ChannelConnected {
			byID[ch.ID] = ch
		}
	}

	var selected []domain.Channel
	overrides := map[int64]string{}
	seen := map[int64]bool{}
	for _, rawID := range r.Form["channel_ids"] {
		cid, err := strconv.ParseInt(strings.TrimSpace(rawID), 10, 64)
		if err != nil || seen[cid] {
			continue
		}
		ch, ok := byID[cid]
		if !ok {
			continue
		}
		seen[cid] = true
		selected = append(selected, ch)
		overrides[cid] = r.FormValue("override_" + strconv.FormatInt(cid, 10))
	}

	var mediaIDs []int64
	for _, rawID := range r.Form["media_ids"] {
		mid, err := strconv.ParseInt(strings.TrimSpace(rawID), 10, 64)
		if err != nil || mid <= 0 {
			continue
		}
		mediaIDs = append(mediaIDs, mid)
	}
	media := s.loadMediaByIDs(r.Context(), mediaIDs)
	preview := buildPreview(selected, baseText, overrides, media)
	s.renderFragment(w, http.StatusOK, "compose_preview", preview)
}

func (s *Server) handleComposeMediaUpload(w http.ResponseWriter, r *http.Request) {
	if s.Service == nil {
		s.renderFragment(w, http.StatusInternalServerError, "compose_media_error", mediaUploadErrorView{Message: "Upload service unavailable."})
		return
	}
	maxBytes := int64(10 << 20)
	if s.Cfg != nil && s.Cfg.MaxUploadBytes > 0 {
		maxBytes = s.Cfg.MaxUploadBytes
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes+(1<<20))
	if err := r.ParseMultipartForm(maxBytes); err != nil {
		s.renderFragment(w, http.StatusOK, "compose_media_error", mediaUploadErrorView{Message: "File is too large or could not be read."})
		return
	}
	file, hdr, err := r.FormFile("file")
	if err != nil {
		s.renderFragment(w, http.StatusOK, "compose_media_error", mediaUploadErrorView{Message: "Choose an image file to upload."})
		return
	}
	defer func() { _ = file.Close() }()

	m, err := s.Service.UploadMedia(r.Context(), file, hdr.Filename)
	if err != nil {
		var ve *domain.ValidationError
		if errors.As(err, &ve) {
			msg := ve.Error()
			for _, v := range ve.Fields {
				msg = v
				break
			}
			s.renderFragment(w, http.StatusOK, "compose_media_error", mediaUploadErrorView{Message: msg})
			return
		}
		s.Logger.Error("media upload failed", "error", err)
		s.renderFragment(w, http.StatusOK, "compose_media_error", mediaUploadErrorView{Message: "Upload failed. Please try again."})
		return
	}

	s.renderFragment(w, http.StatusOK, "compose_media_item", composerMediaView{
		ID:           m.ID,
		OriginalName: m.OriginalName,
		SizeLabel:    formatBytes(m.Size),
		Width:        m.Width,
		Height:       m.Height,
		Mime:         m.Mime,
	})
}

func (s *Server) handleMediaFile(w http.ResponseWriter, r *http.Request) {
	if s.Service == nil {
		http.NotFound(w, r)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	rc, m, err := s.Service.OpenMedia(r.Context(), id)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		s.serverError(w, r, err)
		return
	}
	defer func() { _ = rc.Close() }()

	w.Header().Set("Content-Type", m.Mime)
	w.Header().Set("Content-Disposition", "inline")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	_, _ = io.Copy(w, rc)
}

// textLength counts text the way the network's limit does: X by weighted
// characters, Threads by characters with emojis as UTF-8 bytes, everything
// else by code points.
func textLength(n domain.Network, text string) int {
	switch n {
	case domain.NetworkX:
		return domain.XWeightedLength(text)
	case domain.NetworkThreads:
		return domain.ThreadsTextLength(text)
	default:
		return utf8.RuneCountInString(text)
	}
}
