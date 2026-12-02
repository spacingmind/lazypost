package mcp

import (
	"context"
	"time"

	"github.com/spacingmind/lazypost/internal/core"
	"github.com/spacingmind/lazypost/internal/domain"
)

// toolDef is one MCP tool with its JSON Schema and description.
type toolDef struct {
	Name        string
	Description string
	InputSchema map[string]any
}

func withLimits(desc string) string { return desc + "\n\n" + networkLimitsText }

// reviewNotice is appended to the descriptions of tools that create or
// schedule posts so agents know a human may have to approve the result.
const reviewNotice = "Posts created or scheduled through MCP wait for human review (status pending_review) and are not published until a human approves them, unless the server has review turned off."

func withReviewNotice(desc string) string { return withLimits(desc + "\n\n" + reviewNotice) }

func jsonObject(properties map[string]any, required ...string) map[string]any {
	m := map[string]any{
		"type":                 "object",
		"properties":           properties,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		m["required"] = required
	}
	return m
}

func propString(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func propInteger(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}

func propBool(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}

func propPostID() map[string]any {
	return map[string]any{"type": "integer", "minimum": 1, "description": "Post id."}
}

func propChannelID() map[string]any {
	return map[string]any{"type": "integer", "minimum": 1, "description": "Channel id."}
}

func propStringArray(desc string) map[string]any {
	return map[string]any{"type": "array", "description": desc, "items": map[string]any{"type": "string"}}
}

func propIntArray(desc string) map[string]any {
	return map[string]any{
		"type":        "array",
		"description": desc,
		"items":       map[string]any{"type": "integer", "minimum": 1},
	}
}

func propPerChannelText() map[string]any {
	return map[string]any{
		"type":                 "object",
		"description":          "Optional per-channel text overrides keyed by channel id as a string, for example {\"12\":\"shorter text for X\"}. A missing key uses text.",
		"additionalProperties": map[string]any{"type": "string"},
	}
}

func propPerChannelReplyControl() map[string]any {
	return map[string]any{
		"type":        "object",
		"description": "Optional Threads reply_control per channel, keyed by channel id as a string, for example {\"12\":\"accounts_you_follow\"}. Values: everyone, accounts_you_follow, mentioned_only. Only valid for Threads channels; a missing key uses the network default.",
		"additionalProperties": map[string]any{
			"type": "string",
			"enum": []string{"everyone", "accounts_you_follow", "mentioned_only"},
		},
	}
}

func propScheduledAt() map[string]any {
	return map[string]any{
		"type":        "string",
		"description": "Publish time as RFC3339 in UTC, for example 2026-01-02T15:04:05Z.",
	}
}

func propText() map[string]any {
	return propString("Base text shared by all channels. Instagram posts may be image-only; X and Facebook Page need text.")
}

func propChannelIDs() map[string]any {
	return propIntArray("Channel ids this post targets. At least one is required.")
}

func propMediaIDs() map[string]any {
	return propIntArray("Ordered media ids returned by upload_media_from_url. X allows 4 images; Instagram requires 1-10; Facebook photos are optional.")
}

func propLabelIDs() map[string]any {
	return propIntArray("Label ids to attach to the post.")
}

func propIdempotencyKey() map[string]any {
	return propString("Optional idempotency key. Retrying with the same key returns the existing post instead of creating a duplicate.")
}

// allTools is the authoritative list; the order is stable for clients.
func allTools() []toolDef {
	return []toolDef{
		{
			Name:        "list_channels",
			Description: withLimits("List connected channels with their id, network, handle, status and timezone. Use these ids as channel_ids in the other tools."),
			InputSchema: jsonObject(map[string]any{}),
		},
		{
			Name:        "create_post",
			Description: withReviewNotice("Save a draft post for one or more channels. Nothing is published until schedule_post or add_to_queue is called."),
			InputSchema: jsonObject(map[string]any{
				"text":                      propText(),
				"channel_ids":               propChannelIDs(),
				"per_channel_text":          propPerChannelText(),
				"per_channel_reply_control": propPerChannelReplyControl(),
				"media_ids":                 propMediaIDs(),
				"label_ids":                 propLabelIDs(),
				"idempotency_key":           propIdempotencyKey(),
			}, "channel_ids"),
		},
		{
			Name:        "schedule_post",
			Description: withReviewNotice("Schedule a post at a fixed time. Either create and schedule in one call (text/channel_ids + scheduled_at), or schedule an existing draft (post_id + scheduled_at). Set publish_now to publish as soon as possible instead of scheduling."),
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"post_id":                   propPostID(),
					"text":                      propText(),
					"channel_ids":               propChannelIDs(),
					"per_channel_text":          propPerChannelText(),
					"per_channel_reply_control": propPerChannelReplyControl(),
					"media_ids":                 propMediaIDs(),
					"label_ids":                 propLabelIDs(),
					"idempotency_key":           propIdempotencyKey(),
					"scheduled_at":              propScheduledAt(),
					"publish_now":               propBool("When true, publish as soon as the scheduler picks the post up instead of using scheduled_at."),
				},
				"required":             []string{},
				"additionalProperties": false,
				"anyOf": []any{
					map[string]any{"required": []string{"scheduled_at"}},
					map[string]any{"required": []string{"publish_now"}},
					map[string]any{"required": []string{"post_id"}},
				},
			},
		},
		{
			Name:        "add_to_queue",
			Description: withReviewNotice("Add a post to a channel's queue. Either create and queue in one call (text/channel_ids), or queue an existing draft (post_id). The next free slot is computed in the channel's timezone."),
			InputSchema: jsonObject(map[string]any{
				"post_id":                   propPostID(),
				"text":                      propText(),
				"channel_ids":               propChannelIDs(),
				"per_channel_text":          propPerChannelText(),
				"per_channel_reply_control": propPerChannelReplyControl(),
				"media_ids":                 propMediaIDs(),
				"label_ids":                 propLabelIDs(),
				"idempotency_key":           propIdempotencyKey(),
			}),
		},
		{
			Name:        "list_posts",
			Description: withLimits("List posts with optional filters and cursor pagination. from and to filter on scheduled_at."),
			InputSchema: jsonObject(map[string]any{
				"status": propStringArray("Filter by post status: draft, scheduled, queued, publishing, published, partially_failed, failed, canceled."),
				"channel_id": map[string]any{
					"type": "integer", "minimum": 1, "description": "Only posts targeting this channel id.",
				},
				"label_id": map[string]any{
					"type": "integer", "minimum": 1, "description": "Only posts with this label id.",
				},
				"from":   propString("Start of the scheduled_at range (RFC3339 UTC, inclusive)."),
				"to":     propString("End of the scheduled_at range (RFC3339 UTC, inclusive)."),
				"limit":  propInteger("Page size, default 50, maximum 200."),
				"cursor": propString("Opaque cursor from a previous list_posts response."),
			}),
		},
		{
			Name:        "get_post",
			Description: withLimits("Get one post with its targets, media and labels."),
			InputSchema: jsonObject(map[string]any{
				"post_id": propPostID(),
			}, "post_id"),
		},
		{
			Name:        "update_post",
			Description: withLimits("Update the editable fields of a post that has not been published yet. Only supplied fields change; supplying channel_ids or media_ids or label_ids replaces that whole set."),
			InputSchema: jsonObject(map[string]any{
				"post_id":                   propPostID(),
				"text":                      propText(),
				"channel_ids":               propChannelIDs(),
				"per_channel_text":          propPerChannelText(),
				"per_channel_reply_control": propPerChannelReplyControl(),
				"media_ids":                 propMediaIDs(),
				"label_ids":                 propLabelIDs(),
				"scheduled_at":              propScheduledAt(),
			}, "post_id"),
		},
		{
			Name:        "cancel_post",
			Description: withLimits("Cancel every not-yet-published target of a post."),
			InputSchema: jsonObject(map[string]any{
				"post_id": propPostID(),
			}, "post_id"),
		},
		{
			Name:        "delete_post",
			Description: withLimits("Delete a post and its targets. Published history is removed from lazypost, not from the network."),
			InputSchema: jsonObject(map[string]any{
				"post_id": propPostID(),
			}, "post_id"),
		},
		{
			Name:        "upload_media_from_url",
			Description: withLimits("Import an image from a public URL through the SSRF-safe fetch path and return a media id usable in media_ids."),
			InputSchema: jsonObject(map[string]any{
				"url": propString("Public http(s) URL of the image to import."),
			}, "url"),
		},
		{
			Name:        "get_queue",
			Description: withLimits("List the weekly queue slots of a channel. Weekday 0 is Sunday; time is HH:MM in the channel's timezone."),
			InputSchema: jsonObject(map[string]any{
				"channel_id": propChannelID(),
			}, "channel_id"),
		},
		{
			Name:        "set_queue",
			Description: withLimits("Replace all weekly queue slots of a channel. Weekday 0 is Sunday; time is HH:MM in the channel's timezone."),
			InputSchema: jsonObject(map[string]any{
				"channel_id": propChannelID(),
				"slots": map[string]any{
					"type":        "array",
					"description": "The complete new slot list. An empty array clears the queue.",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"weekday": map[string]any{
								"type": "integer", "minimum": 0, "maximum": 6,
								"description": "Day of week, 0 = Sunday ... 6 = Saturday.",
							},
							"time": map[string]any{
								"type": "string", "description": "Local time of day in HH:MM (24h), in the channel's timezone.",
							},
						},
						"required":             []string{"weekday", "time"},
						"additionalProperties": false,
					},
				},
			}, "channel_id", "slots"),
		},
		{
			Name:        "list_labels",
			Description: withLimits("List labels that can be attached to posts with label_ids."),
			InputSchema: jsonObject(map[string]any{}),
		},
	}
}

// approvalTools are advertised only when the agent_can_approve setting is true.
func approvalTools() []toolDef {
	return []toolDef{
		{
			Name:        "approve_post",
			Description: withLimits("Approve a post in pending_review, keeping the mode and timing originally requested. Available only when agent_can_approve is true. By default, a human reviews held posts in the web UI."),
			InputSchema: jsonObject(map[string]any{
				"post_id": propPostID(),
			}, "post_id"),
		},
		{
			Name:        "reject_post",
			Description: withLimits("Reject a post in pending_review and release the queue slot it held. An optional note is stored on the post. Available only when agent_can_approve is true. By default, a human reviews held posts in the web UI."),
			InputSchema: jsonObject(map[string]any{
				"post_id": propPostID(),
				"note":    propString("Optional reviewer note."),
			}, "post_id"),
		},
	}
}

func toolsFor(canApprove bool) []toolDef {
	defs := allTools()
	if canApprove {
		defs = append(defs, approvalTools()...)
	}
	return defs
}

func isApprovalTool(name string) bool { return name == "approve_post" || name == "reject_post" }

func isKnownTool(name string) bool {
	for _, t := range append(allTools(), approvalTools()...) {
		if t.Name == name {
			return true
		}
	}
	return false
}

// canApprove reads the per-server setting that allows MCP agents to approve
// posts. Any read failure leaves the tools disabled (fail closed).
func (h *handler) canApprove(ctx context.Context) bool {
	allowed, _ := core.AgentCanApprove(ctx, h.svc)
	return allowed
}

// callTool decodes arguments, invokes the service and returns the structured
// result. Argument problems and service errors are returned as errors and
// rendered by the caller as isError tool results.
func (h *handler) callTool(ctx context.Context, name string, rawArgs []byte) (any, error) {
	switch name {
	case "list_channels":
		var args struct{}
		if aerr := decodeArgs(rawArgs, &args); aerr != nil {
			return nil, aerr
		}
		channels, err := h.svc.ListChannels(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]channelDTO, 0, len(channels))
		for _, c := range channels {
			out = append(out, channelDTOFrom(c))
		}
		return map[string]any{"channels": out}, nil

	case "create_post":
		var args createArgs
		if aerr := decodeArgs(rawArgs, &args); aerr != nil {
			return nil, aerr
		}
		targets, aerr := buildTargets(args.ChannelIDs, args.PerChannelText, args.PerChannelReplyControl)
		if aerr != nil {
			return nil, aerr
		}
		post, err := h.svc.CreatePost(ctx, core.CreatePostInput{
			Text:           stringValue(args.Text),
			Targets:        targets,
			MediaIDs:       args.MediaIDs,
			LabelIDs:       args.LabelIDs,
			Mode:           core.ModeDraft,
			IdempotencyKey: args.IdempotencyKey,
			Source:         core.SourceMCP,
		})
		if err != nil {
			return nil, err
		}
		return postDTOFrom(post), nil

	case "schedule_post":
		var args scheduleArgs
		if aerr := decodeArgs(rawArgs, &args); aerr != nil {
			return nil, aerr
		}
		return h.schedulePost(ctx, args)

	case "add_to_queue":
		var args queueArgs
		if aerr := decodeArgs(rawArgs, &args); aerr != nil {
			return nil, aerr
		}
		return h.addToQueue(ctx, args)

	case "list_posts":
		var args listPostsArgs
		if aerr := decodeArgs(rawArgs, &args); aerr != nil {
			return nil, aerr
		}
		return h.listPosts(ctx, args)

	case "get_post":
		var args postIDArgs
		if aerr := decodeArgs(rawArgs, &args); aerr != nil {
			return nil, aerr
		}
		id, aerr := requiredPostID(&args)
		if aerr != nil {
			return nil, aerr
		}
		post, err := h.svc.GetPost(ctx, id)
		if err != nil {
			return nil, err
		}
		return postDTOFrom(post), nil

	case "update_post":
		var args updateArgs
		if aerr := decodeArgs(rawArgs, &args); aerr != nil {
			return nil, aerr
		}
		return h.updatePost(ctx, args)

	case "cancel_post":
		var args postIDArgs
		if aerr := decodeArgs(rawArgs, &args); aerr != nil {
			return nil, aerr
		}
		id, aerr := requiredPostID(&args)
		if aerr != nil {
			return nil, aerr
		}
		post, err := h.svc.CancelPost(ctx, id)
		if err != nil {
			return nil, err
		}
		return postDTOFrom(post), nil

	case "delete_post":
		var args postIDArgs
		if aerr := decodeArgs(rawArgs, &args); aerr != nil {
			return nil, aerr
		}
		id, aerr := requiredPostID(&args)
		if aerr != nil {
			return nil, aerr
		}
		if err := h.svc.DeletePost(ctx, id); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": true, "post_id": id}, nil

	case "upload_media_from_url":
		var args uploadArgs
		if aerr := decodeArgs(rawArgs, &args); aerr != nil {
			return nil, aerr
		}
		if args.URL == nil || *args.URL == "" {
			return nil, argError("url is required")
		}
		media, err := h.svc.ImportMediaFromURL(ctx, *args.URL)
		if err != nil {
			return nil, err
		}
		return mediaDTOFrom(media), nil

	case "get_queue":
		var args getQueueArgs
		if aerr := decodeArgs(rawArgs, &args); aerr != nil {
			return nil, aerr
		}
		if args.ChannelID == nil || *args.ChannelID <= 0 {
			return nil, argError("channel_id is required and must be a positive integer")
		}
		slots, err := h.svc.GetQueue(ctx, *args.ChannelID)
		if err != nil {
			return nil, err
		}
		out := make([]queueSlotDTO, 0, len(slots))
		for _, s := range slots {
			out = append(out, queueSlotDTOFrom(s))
		}
		return map[string]any{"channel_id": *args.ChannelID, "slots": out}, nil

	case "set_queue":
		var args setQueueArgs
		if aerr := decodeArgs(rawArgs, &args); aerr != nil {
			return nil, aerr
		}
		return h.setQueue(ctx, args)

	case "approve_post":
		var args reviewArgs
		if aerr := decodeArgs(rawArgs, &args); aerr != nil {
			return nil, aerr
		}
		id, aerr := requiredPostID(&postIDArgs{PostID: args.PostID})
		if aerr != nil {
			return nil, aerr
		}
		post, err := h.svc.ApprovePost(ctx, id)
		if err != nil {
			return nil, err
		}
		return postDTOFrom(post), nil

	case "reject_post":
		var args reviewArgs
		if aerr := decodeArgs(rawArgs, &args); aerr != nil {
			return nil, aerr
		}
		id, aerr := requiredPostID(&postIDArgs{PostID: args.PostID})
		if aerr != nil {
			return nil, aerr
		}
		post, err := h.svc.RejectPost(ctx, id, stringValue(args.Note))
		if err != nil {
			return nil, err
		}
		return postDTOFrom(post), nil

	case "list_labels":
		var args listLabelsArgs
		if aerr := decodeArgs(rawArgs, &args); aerr != nil {
			return nil, aerr
		}
		labels, err := h.svc.ListLabels(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]labelDTO, 0, len(labels))
		for _, l := range labels {
			out = append(out, labelDTOFrom(l))
		}
		return map[string]any{"labels": out}, nil

	default:
		return nil, argError("unknown tool %q", name)
	}
}

func (h *handler) schedulePost(ctx context.Context, args scheduleArgs) (any, error) {
	publishNow := boolValue(args.PublishNow)

	if args.PostID != nil {
		if *args.PostID <= 0 {
			return nil, argError("post_id must be a positive integer")
		}
		in := core.UpdatePostInput{Text: args.Text, Source: core.SourceMCP}
		if args.ChannelIDs != nil || args.PerChannelText != nil || args.PerChannelReplyControl != nil {
			if args.ChannelIDs == nil {
				return nil, argError("channel_ids is required when per_channel_text or per_channel_reply_control is set")
			}
			targets, aerr := buildTargets(*args.ChannelIDs, mapValue(args.PerChannelText), mapValue(args.PerChannelReplyControl))
			if aerr != nil {
				return nil, aerr
			}
			in.Targets = &targets
		}
		if args.MediaIDs != nil {
			ids := append([]int64(nil), (*args.MediaIDs)...)
			in.MediaIDs = &ids
		}
		if args.LabelIDs != nil {
			ids := append([]int64(nil), (*args.LabelIDs)...)
			in.LabelIDs = &ids
		}
		if publishNow {
			mode := core.ModeNow
			in.Mode = &mode
		} else {
			at, aerr := requiredRFC3339("scheduled_at", args.ScheduledAt)
			if aerr != nil {
				return nil, aerr
			}
			mode := core.ModeSchedule
			in.Mode = &mode
			in.ScheduledAt = &at
		}
		post, err := h.svc.UpdatePost(ctx, *args.PostID, in)
		if err != nil {
			return nil, err
		}
		return postDTOFrom(post), nil
	}

	var ids []int64
	if args.ChannelIDs != nil {
		ids = *args.ChannelIDs
	}
	targets, aerr := buildTargets(ids, mapValue(args.PerChannelText), mapValue(args.PerChannelReplyControl))
	if aerr != nil {
		return nil, aerr
	}
	in := core.CreatePostInput{
		Text:           stringValue(args.Text),
		Targets:        targets,
		MediaIDs:       sliceValue(args.MediaIDs),
		LabelIDs:       sliceValue(args.LabelIDs),
		IdempotencyKey: args.IdempotencyKey,
		Source:         core.SourceMCP,
	}
	if publishNow {
		in.Mode = core.ModeNow
	} else {
		at, aerr := requiredRFC3339("scheduled_at", args.ScheduledAt)
		if aerr != nil {
			return nil, aerr
		}
		in.Mode = core.ModeSchedule
		in.ScheduledAt = &at
	}
	post, err := h.svc.CreatePost(ctx, in)
	if err != nil {
		return nil, err
	}
	return postDTOFrom(post), nil
}

func (h *handler) addToQueue(ctx context.Context, args queueArgs) (any, error) {
	if args.PostID != nil {
		if *args.PostID <= 0 {
			return nil, argError("post_id must be a positive integer")
		}
		mode := core.ModeQueue
		post, err := h.svc.UpdatePost(ctx, *args.PostID, core.UpdatePostInput{Mode: &mode, Source: core.SourceMCP})
		if err != nil {
			return nil, err
		}
		return postDTOFrom(post), nil
	}
	targets, aerr := buildTargets(args.ChannelIDs, args.PerChannelText, args.PerChannelReplyControl)
	if aerr != nil {
		return nil, aerr
	}
	post, err := h.svc.CreatePost(ctx, core.CreatePostInput{
		Text:           stringValue(args.Text),
		Targets:        targets,
		MediaIDs:       args.MediaIDs,
		LabelIDs:       args.LabelIDs,
		Mode:           core.ModeQueue,
		IdempotencyKey: args.IdempotencyKey,
		Source:         core.SourceMCP,
	})
	if err != nil {
		return nil, err
	}
	return postDTOFrom(post), nil
}

func (h *handler) listPosts(ctx context.Context, args listPostsArgs) (any, error) {
	statuses := make([]domain.PostStatus, 0, len(args.Status))
	for _, raw := range args.Status {
		st := domain.PostStatus(raw)
		if !validPostStatus(st) {
			return nil, argError("status %q is not a valid post status", raw)
		}
		statuses = append(statuses, st)
	}
	from, aerr := parseRFC3339("from", args.From)
	if aerr != nil {
		return nil, aerr
	}
	to, aerr := parseRFC3339("to", args.To)
	if aerr != nil {
		return nil, aerr
	}
	if args.Limit != nil && *args.Limit <= 0 {
		return nil, argError("limit must be a positive integer")
	}
	filter := core.ListPostsFilter{
		Statuses: statuses,
		From:     from,
		To:       to,
		Cursor:   stringValue(args.Cursor),
	}
	if args.ChannelID != nil {
		filter.ChannelID = *args.ChannelID
	}
	if args.LabelID != nil {
		filter.LabelID = *args.LabelID
	}
	if args.Limit != nil {
		filter.Limit = *args.Limit
	}
	page, err := h.svc.ListPosts(ctx, filter)
	if err != nil {
		return nil, err
	}
	posts := make([]postDTO, 0, len(page.Posts))
	for _, p := range page.Posts {
		posts = append(posts, postDTOFrom(p))
	}
	return postsPageDTO{Posts: posts, NextCursor: page.NextCursor}, nil
}

func (h *handler) updatePost(ctx context.Context, args updateArgs) (any, error) {
	id, aerr := requiredPostID(&postIDArgs{PostID: args.PostID})
	if aerr != nil {
		return nil, aerr
	}
	in := core.UpdatePostInput{Text: args.Text, Source: core.SourceMCP}
	if args.ScheduledAt != nil {
		at, aerr := parseRFC3339("scheduled_at", args.ScheduledAt)
		if aerr != nil {
			return nil, aerr
		}
		in.ScheduledAt = at
	}
	if args.ChannelIDs != nil || args.PerChannelText != nil || args.PerChannelReplyControl != nil {
		if args.ChannelIDs == nil {
			return nil, argError("channel_ids is required when per_channel_text or per_channel_reply_control is set")
		}
		targets, aerr := buildTargets(*args.ChannelIDs, mapValue(args.PerChannelText), mapValue(args.PerChannelReplyControl))
		if aerr != nil {
			return nil, aerr
		}
		in.Targets = &targets
	}
	if args.MediaIDs != nil {
		ids := append([]int64(nil), (*args.MediaIDs)...)
		in.MediaIDs = &ids
	}
	if args.LabelIDs != nil {
		ids := append([]int64(nil), (*args.LabelIDs)...)
		in.LabelIDs = &ids
	}
	post, err := h.svc.UpdatePost(ctx, id, in)
	if err != nil {
		return nil, err
	}
	return postDTOFrom(post), nil
}

func (h *handler) setQueue(ctx context.Context, args setQueueArgs) (any, error) {
	if args.ChannelID == nil || *args.ChannelID <= 0 {
		return nil, argError("channel_id is required and must be a positive integer")
	}
	if args.Slots == nil {
		return nil, argError("slots is required")
	}
	slots := make([]domain.QueueSlot, 0, len(*args.Slots))
	for i, raw := range *args.Slots {
		if raw.Weekday == nil {
			return nil, argError("slots[%d].weekday is required", i)
		}
		if *raw.Weekday < 0 || *raw.Weekday > 6 {
			return nil, argError("slots[%d].weekday must be between 0 (Sunday) and 6 (Saturday)", i)
		}
		if raw.Time == nil || *raw.Time == "" {
			return nil, argError("slots[%d].time is required", i)
		}
		if _, err := time.Parse("15:04", *raw.Time); err != nil {
			return nil, argError("slots[%d].time must be HH:MM in 24h form", i)
		}
		slots = append(slots, domain.QueueSlot{
			ChannelID: *args.ChannelID,
			Weekday:   time.Weekday(*raw.Weekday),
			TimeOfDay: *raw.Time,
		})
	}
	saved, err := h.svc.SetQueue(ctx, *args.ChannelID, slots)
	if err != nil {
		return nil, err
	}
	out := make([]queueSlotDTO, 0, len(saved))
	for _, s := range saved {
		out = append(out, queueSlotDTOFrom(s))
	}
	return map[string]any{"channel_id": *args.ChannelID, "slots": out}, nil
}

func stringValue(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func sliceValue(p *[]int64) []int64 {
	if p == nil {
		return nil
	}
	return *p
}

func mapValue(p *map[string]string) map[string]string {
	if p == nil {
		return nil
	}
	return *p
}
