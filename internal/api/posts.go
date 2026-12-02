package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/spacingmind/lazypost/internal/core"
	"github.com/spacingmind/lazypost/internal/domain"
)

func (h *handler) handleCreatePost(w http.ResponseWriter, r *http.Request) {
	var req createPostRequest
	if herr := h.decodeJSON(w, r, &req); herr != nil {
		h.writeError(w, r, herr)
		return
	}
	key := req.IdempotencyKey
	if key == "" {
		key = strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	}
	mode := core.PostMode(req.Mode)
	if mode == "" {
		mode = core.ModeDraft
	}
	in := core.CreatePostInput{
		Text:           req.Text,
		Targets:        targetInputsFrom(req.Targets),
		MediaIDs:       req.MediaIDs,
		LabelIDs:       req.LabelIDs,
		Mode:           mode,
		ScheduledAt:    timePtrUTC(req.ScheduledAt),
		IdempotencyKey: key,
		Source:         core.SourceAPI,
	}
	post, err := h.svc.CreatePost(r.Context(), in)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	w.Header().Set("Location", fmt.Sprintf("/api/v1/posts/%d", post.ID))
	h.writeJSON(w, http.StatusCreated, postDTOFrom(post))
}

func (h *handler) handleListPosts(w http.ResponseWriter, r *http.Request) {
	statuses, herr := parseStatuses(r)
	if herr != nil {
		h.writeError(w, r, herr)
		return
	}
	channelID, herr := queryInt64(r, "channel_id")
	if herr != nil {
		h.writeError(w, r, herr)
		return
	}
	labelID, herr := queryInt64(r, "label_id")
	if herr != nil {
		h.writeError(w, r, herr)
		return
	}
	from, herr := queryTime(r, "from")
	if herr != nil {
		h.writeError(w, r, herr)
		return
	}
	to, herr := queryTime(r, "to")
	if herr != nil {
		h.writeError(w, r, herr)
		return
	}
	limit, herr := queryLimit(r)
	if herr != nil {
		h.writeError(w, r, herr)
		return
	}
	page, err := h.svc.ListPosts(r.Context(), core.ListPostsFilter{
		Statuses:  statuses,
		ChannelID: channelID,
		LabelID:   labelID,
		From:      from,
		To:        to,
		Limit:     limit,
		Cursor:    r.URL.Query().Get("cursor"),
	})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	posts := make([]postDTO, 0, len(page.Posts))
	for _, p := range page.Posts {
		posts = append(posts, postDTOFrom(p))
	}
	h.writeJSON(w, http.StatusOK, postsPageDTO{Posts: posts, NextCursor: page.NextCursor})
}

func (h *handler) handleGetPost(w http.ResponseWriter, r *http.Request) {
	id, herr := pathID(r)
	if herr != nil {
		h.writeError(w, r, herr)
		return
	}
	post, err := h.svc.GetPost(r.Context(), id)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	h.writeJSON(w, http.StatusOK, postDTOFrom(post))
}

func (h *handler) handleUpdatePost(w http.ResponseWriter, r *http.Request) {
	id, herr := pathID(r)
	if herr != nil {
		h.writeError(w, r, herr)
		return
	}
	var req updatePostRequest
	if herr := h.decodeJSON(w, r, &req); herr != nil {
		h.writeError(w, r, herr)
		return
	}
	in := core.UpdatePostInput{
		Text:        req.Text,
		ScheduledAt: timePtrUTC(req.ScheduledAt),
		Source:      core.SourceAPI,
	}
	if req.Targets != nil {
		targets := targetInputsFrom(*req.Targets)
		in.Targets = &targets
	}
	if req.MediaIDs != nil {
		ids := append([]int64(nil), (*req.MediaIDs)...)
		in.MediaIDs = &ids
	}
	if req.LabelIDs != nil {
		ids := append([]int64(nil), (*req.LabelIDs)...)
		in.LabelIDs = &ids
	}
	if req.Mode != nil {
		mode := core.PostMode(*req.Mode)
		in.Mode = &mode
	}
	post, err := h.svc.UpdatePost(r.Context(), id, in)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	h.writeJSON(w, http.StatusOK, postDTOFrom(post))
}

func (h *handler) handleDeletePost(w http.ResponseWriter, r *http.Request) {
	id, herr := pathID(r)
	if herr != nil {
		h.writeError(w, r, herr)
		return
	}
	if err := h.svc.DeletePost(r.Context(), id); err != nil {
		h.writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) handleCancelPost(w http.ResponseWriter, r *http.Request) {
	h.postAction(w, r, h.svc.CancelPost)
}

func (h *handler) handleRetryPost(w http.ResponseWriter, r *http.Request) {
	h.postAction(w, r, h.svc.RetryFailedTargets)
}

func (h *handler) handleApprovePost(w http.ResponseWriter, r *http.Request) {
	if !h.requireAgentApproval(w, r) {
		return
	}
	h.postAction(w, r, h.svc.ApprovePost)
}

func (h *handler) requireAgentApproval(w http.ResponseWriter, r *http.Request) bool {
	allowed, err := core.AgentCanApprove(r.Context(), h.svc)
	if err != nil {
		h.writeError(w, r, err)
		return false
	}
	if !allowed {
		h.writeError(w, r, &httpError{
			status:  http.StatusForbidden,
			code:    "approval_requires_human",
			message: "Approve or reject this post on the Review page in the web UI.",
		})
	}
	return allowed
}

// handleRejectPost takes an optional {"note":"..."} body; an empty body is a
// rejection without a note.
func (h *handler) handleRejectPost(w http.ResponseWriter, r *http.Request) {
	if !h.requireAgentApproval(w, r) {
		return
	}
	id, herr := pathID(r)
	if herr != nil {
		h.writeError(w, r, herr)
		return
	}
	var req rejectPostRequest
	if herr := h.decodeOptionalJSON(w, r, &req); herr != nil {
		h.writeError(w, r, herr)
		return
	}
	post, err := h.svc.RejectPost(r.Context(), id, req.Note)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	h.writeJSON(w, http.StatusOK, postDTOFrom(post))
}

// decodeOptionalJSON decodes at most one JSON object, treating an empty body
// as an omitted object. Unknown fields and trailing data are still rejected.
func (h *handler) decodeOptionalJSON(w http.ResponseWriter, r *http.Request, dst any) *httpError {
	r.Body = http.MaxBytesReader(w, r.Body, h.maxBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return decodeError(err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return badRequest("request body must contain a single JSON object")
	}
	return nil
}

// postAction runs a post transition that returns the updated post.
func (h *handler) postAction(w http.ResponseWriter, r *http.Request, fn func(context.Context, int64) (domain.Post, error)) {
	id, herr := pathID(r)
	if herr != nil {
		h.writeError(w, r, herr)
		return
	}
	post, err := fn(r.Context(), id)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	h.writeJSON(w, http.StatusOK, postDTOFrom(post))
}

func parseStatuses(r *http.Request) ([]domain.PostStatus, *httpError) {
	var out []domain.PostStatus
	for _, raw := range r.URL.Query()["status"] {
		for _, part := range strings.Split(raw, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			st := domain.PostStatus(part)
			if !validPostStatus(st) {
				return nil, badRequest("invalid status: " + part)
			}
			out = append(out, st)
		}
	}
	return out, nil
}

func validPostStatus(s domain.PostStatus) bool {
	switch s {
	case domain.PostDraft, domain.PostScheduled, domain.PostQueued, domain.PostPublishing,
		domain.PostPublished, domain.PostPartiallyFailed, domain.PostFailed, domain.PostCanceled,
		domain.PostPendingReview, domain.PostRejected:
		return true
	default:
		return false
	}
}

func queryLimit(r *http.Request) (int, *httpError) {
	raw := strings.TrimSpace(r.URL.Query().Get("limit"))
	if raw == "" {
		return 0, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v <= 0 {
		return 0, badRequest("invalid limit")
	}
	return v, nil
}
