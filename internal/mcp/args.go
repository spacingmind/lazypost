package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/spacingmind/lazypost/internal/core"
	"github.com/spacingmind/lazypost/internal/domain"
)

// argumentError is a tool-level problem in the arguments a client supplied.
// It is rendered as an isError tool result naming the offending argument,
// never as a JSON-RPC protocol error.
type argumentError struct {
	msg string
}

func (e *argumentError) Error() string { return e.msg }

func argError(format string, args ...any) *argumentError {
	return &argumentError{msg: fmt.Sprintf(format, args...)}
}

// decodeArgs decodes tool arguments strictly: unknown fields and wrong types
// are rejected. A missing arguments object (or null) is treated as {}.
func decodeArgs(raw json.RawMessage, dst any) *argumentError {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = json.RawMessage("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return argError("invalid arguments: %v", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return argError("invalid arguments: unexpected trailing data")
	}
	return nil
}

type createArgs struct {
	Text                   *string           `json:"text"`
	ChannelIDs             []int64           `json:"channel_ids"`
	PerChannelText         map[string]string `json:"per_channel_text"`
	PerChannelReplyControl map[string]string `json:"per_channel_reply_control"`
	MediaIDs               []int64           `json:"media_ids"`
	LabelIDs               []int64           `json:"label_ids"`
	IdempotencyKey         string            `json:"idempotency_key"`
}

type scheduleArgs struct {
	PostID                 *int64             `json:"post_id"`
	Text                   *string            `json:"text"`
	ChannelIDs             *[]int64           `json:"channel_ids"`
	PerChannelText         *map[string]string `json:"per_channel_text"`
	PerChannelReplyControl *map[string]string `json:"per_channel_reply_control"`
	MediaIDs               *[]int64           `json:"media_ids"`
	LabelIDs               *[]int64           `json:"label_ids"`
	IdempotencyKey         string             `json:"idempotency_key"`
	ScheduledAt            *string            `json:"scheduled_at"`
	PublishNow             *bool              `json:"publish_now"`
}

type queueArgs struct {
	PostID                 *int64            `json:"post_id"`
	Text                   *string           `json:"text"`
	ChannelIDs             []int64           `json:"channel_ids"`
	PerChannelText         map[string]string `json:"per_channel_text"`
	PerChannelReplyControl map[string]string `json:"per_channel_reply_control"`
	MediaIDs               []int64           `json:"media_ids"`
	LabelIDs               []int64           `json:"label_ids"`
	IdempotencyKey         string            `json:"idempotency_key"`
}

type updateArgs struct {
	PostID                 *int64             `json:"post_id"`
	Text                   *string            `json:"text"`
	ChannelIDs             *[]int64           `json:"channel_ids"`
	PerChannelText         *map[string]string `json:"per_channel_text"`
	PerChannelReplyControl *map[string]string `json:"per_channel_reply_control"`
	MediaIDs               *[]int64           `json:"media_ids"`
	LabelIDs               *[]int64           `json:"label_ids"`
	ScheduledAt            *string            `json:"scheduled_at"`
}

type listPostsArgs struct {
	Status    []string `json:"status"`
	ChannelID *int64   `json:"channel_id"`
	LabelID   *int64   `json:"label_id"`
	From      *string  `json:"from"`
	To        *string  `json:"to"`
	Limit     *int     `json:"limit"`
	Cursor    *string  `json:"cursor"`
}

type postIDArgs struct {
	PostID *int64 `json:"post_id"`
}

type reviewArgs struct {
	PostID *int64  `json:"post_id"`
	Note   *string `json:"note"`
}

type uploadArgs struct {
	URL *string `json:"url"`
}

type getQueueArgs struct {
	ChannelID *int64 `json:"channel_id"`
}

type slotArg struct {
	Weekday *int    `json:"weekday"`
	Time    *string `json:"time"`
}

type setQueueArgs struct {
	ChannelID *int64     `json:"channel_id"`
	Slots     *[]slotArg `json:"slots"`
}

type listLabelsArgs struct{}

func stringPtr(v string) *string { return &v }

func boolValue(p *bool) bool {
	if p == nil {
		return false
	}
	return *p
}

// requiredPostID returns the post id or an argument error naming it.
func requiredPostID(args *postIDArgs) (int64, *argumentError) {
	if args.PostID == nil || *args.PostID <= 0 {
		return 0, argError("post_id is required and must be a positive integer")
	}
	return *args.PostID, nil
}

// buildTargets turns channel_ids plus the optional per-channel text and
// reply_control maps into core.TargetInput values. Every map key must name a
// channel in channel_ids, so a typo is reported instead of silently ignored.
// The reply_control values themselves are validated by the service.
func buildTargets(ids []int64, perText, perReply map[string]string) ([]core.TargetInput, *argumentError) {
	if len(ids) == 0 {
		return nil, argError("channel_ids is required and must contain at least one channel id")
	}
	seen := make(map[int64]struct{}, len(ids))
	for _, id := range ids {
		if id <= 0 {
			return nil, argError("channel_ids must contain only positive channel ids")
		}
		seen[id] = struct{}{}
	}
	for _, m := range []struct {
		name string
		keys map[string]string
	}{{"per_channel_text", perText}, {"per_channel_reply_control", perReply}} {
		for key := range m.keys {
			id, err := strconv.ParseInt(key, 10, 64)
			if err != nil {
				return nil, argError("%s key %q is not a channel id", m.name, key)
			}
			if _, ok := seen[id]; !ok {
				return nil, argError("%s key %q is not present in channel_ids", m.name, key)
			}
		}
	}
	out := make([]core.TargetInput, 0, len(ids))
	for _, id := range ids {
		key := strconv.FormatInt(id, 10)
		t := core.TargetInput{ChannelID: id, ReplyControl: perReply[key]}
		if text, ok := perText[key]; ok {
			t.Text = stringPtr(text)
		}
		out = append(out, t)
	}
	return out, nil
}

// parseRFC3339 parses an optional RFC3339 timestamp and normalises it to UTC.
func parseRFC3339(name string, raw *string) (*time.Time, *argumentError) {
	if raw == nil {
		return nil, nil
	}
	s := strings.TrimSpace(*raw)
	if s == "" {
		return nil, argError("%s must be an RFC3339 timestamp in UTC", name)
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return nil, argError("%s must be an RFC3339 timestamp in UTC (for example 2026-01-02T15:04:05Z)", name)
	}
	t = t.UTC()
	return &t, nil
}

func requiredRFC3339(name string, raw *string) (time.Time, *argumentError) {
	t, aerr := parseRFC3339(name, raw)
	if aerr != nil {
		return time.Time{}, aerr
	}
	if t == nil {
		return time.Time{}, argError("%s is required and must be an RFC3339 timestamp in UTC", name)
	}
	return *t, nil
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
