package mcp

import (
	"context"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/spacingmind/lazypost/internal/core"
	"github.com/spacingmind/lazypost/internal/domain"
)

const fakeToken = "lzp_test_token"

// fakeService is an in-memory core.Service used only by the MCP tests. It
// records inputs so tests can assert what the tool layer sent to the service.
type fakeService struct {
	mu sync.Mutex

	token string

	posts    map[int64]domain.Post
	nextID   int64
	channels map[int64]domain.Channel
	queue    map[int64][]domain.QueueSlot
	labels   []domain.Label
	settings map[string]string

	createInputs []core.CreatePostInput
	updateInputs []core.UpdatePostInput
	updateIDs    []int64
	importURLs   []string

	createErr error
	updateErr error
	getErr    error
}

func newFakeService() *fakeService {
	return &fakeService{
		token:  fakeToken,
		nextID: 100,
		posts:  make(map[int64]domain.Post),
		channels: map[int64]domain.Channel{
			1: {ID: 1, Network: domain.NetworkX, DisplayName: "X account", Handle: "@x", Status: domain.ChannelConnected, Timezone: "UTC"},
			2: {ID: 2, Network: domain.NetworkInstagram, DisplayName: "IG account", Handle: "@ig", Status: domain.ChannelConnected, Timezone: "Asia/Ho_Chi_Minh"},
		},
		queue: map[int64][]domain.QueueSlot{
			1: {{ID: 1, ChannelID: 1, Weekday: time.Monday, TimeOfDay: "09:00"}},
		},
		labels: []domain.Label{{ID: 1, Name: "launch", Color: "#ff0000"}},
		settings: map[string]string{
			core.SettingReviewRequiredFor: core.ReviewAPI,
			core.SettingMCPCanApprove:     "false",
		},
	}
}

func (f *fakeService) AuthenticateToken(_ context.Context, plaintext string) (domain.APIToken, error) {
	if plaintext != f.token {
		return domain.APIToken{}, domain.ErrUnauthorized
	}
	return domain.APIToken{ID: 1, Name: "test"}, nil
}

func postStatusForMode(mode core.PostMode) domain.PostStatus {
	switch mode {
	case core.ModeSchedule:
		return domain.PostScheduled
	case core.ModeQueue:
		return domain.PostQueued
	case core.ModeNow:
		return domain.PostScheduled
	default:
		return domain.PostDraft
	}
}

func targetStatusForMode(mode core.PostMode) domain.TargetStatus {
	if mode == core.ModeDraft {
		return domain.TargetPending
	}
	return domain.TargetScheduled
}

func (f *fakeService) buildTargets(postID int64, in []core.TargetInput, mode core.PostMode) []domain.Target {
	out := make([]domain.Target, 0, len(in))
	for i, t := range in {
		out = append(out, domain.Target{
			ID:           postID*100 + int64(i),
			PostID:       postID,
			ChannelID:    t.ChannelID,
			TextOverride: t.Text,
			ReplyControl: t.ReplyControl,
			Status:       targetStatusForMode(mode),
		})
	}
	return out
}

func (f *fakeService) CreatePost(_ context.Context, in core.CreatePostInput) (domain.Post, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createInputs = append(f.createInputs, in)
	if f.createErr != nil {
		return domain.Post{}, f.createErr
	}
	f.nextID++
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	p := domain.Post{
		ID:             f.nextID,
		Status:         postStatusForMode(in.Mode),
		BaseText:       in.Text,
		IdempotencyKey: in.IdempotencyKey,
		Targets:        f.buildTargets(f.nextID, in.Targets, in.Mode),
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if in.ScheduledAt != nil {
		at := in.ScheduledAt.UTC()
		p.ScheduledAt = &at
	}
	for _, id := range in.MediaIDs {
		p.Media = append(p.Media, domain.Media{ID: id})
	}
	for _, id := range in.LabelIDs {
		p.Labels = append(p.Labels, domain.Label{ID: id, Name: "label"})
	}
	f.posts[p.ID] = p
	return p, nil
}

func (f *fakeService) UpdatePost(_ context.Context, id int64, in core.UpdatePostInput) (domain.Post, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updateIDs = append(f.updateIDs, id)
	f.updateInputs = append(f.updateInputs, in)
	if f.updateErr != nil {
		return domain.Post{}, f.updateErr
	}
	p, ok := f.posts[id]
	if !ok {
		return domain.Post{}, domain.ErrNotFound
	}
	if in.Text != nil {
		p.BaseText = *in.Text
	}
	if in.Targets != nil {
		mode := core.ModeDraft
		if in.Mode != nil {
			mode = *in.Mode
		}
		p.Targets = f.buildTargets(id, *in.Targets, mode)
	}
	if in.MediaIDs != nil {
		p.Media = nil
		for _, mid := range *in.MediaIDs {
			p.Media = append(p.Media, domain.Media{ID: mid})
		}
	}
	if in.LabelIDs != nil {
		p.Labels = nil
		for _, lid := range *in.LabelIDs {
			p.Labels = append(p.Labels, domain.Label{ID: lid, Name: "label"})
		}
	}
	if in.Mode != nil {
		p.Status = postStatusForMode(*in.Mode)
		for i := range p.Targets {
			p.Targets[i].Status = targetStatusForMode(*in.Mode)
		}
	}
	if in.ScheduledAt != nil {
		at := in.ScheduledAt.UTC()
		p.ScheduledAt = &at
	}
	p.UpdatedAt = time.Date(2026, 1, 1, 0, 1, 0, 0, time.UTC)
	f.posts[id] = p
	return p, nil
}

func (f *fakeService) GetPost(_ context.Context, id int64) (domain.Post, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErr != nil {
		return domain.Post{}, f.getErr
	}
	p, ok := f.posts[id]
	if !ok {
		return domain.Post{}, domain.ErrNotFound
	}
	return p, nil
}

func (f *fakeService) ListPosts(_ context.Context, filter core.ListPostsFilter) (core.PostPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []domain.Post
	for _, p := range f.posts {
		if len(filter.Statuses) > 0 {
			found := false
			for _, s := range filter.Statuses {
				if p.Status == s {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		out = append(out, p)
	}
	return core.PostPage{Posts: out}, nil
}

func (f *fakeService) DeletePost(_ context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.posts[id]; !ok {
		return domain.ErrNotFound
	}
	delete(f.posts, id)
	return nil
}

func (f *fakeService) CancelPost(_ context.Context, id int64) (domain.Post, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.posts[id]
	if !ok {
		return domain.Post{}, domain.ErrNotFound
	}
	p.Status = domain.PostCanceled
	for i := range p.Targets {
		if p.Targets[i].Status != domain.TargetPublished {
			p.Targets[i].Status = domain.TargetCanceled
		}
	}
	f.posts[id] = p
	return p, nil
}

func (f *fakeService) RetryFailedTargets(_ context.Context, id int64) (domain.Post, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.posts[id]
	if !ok {
		return domain.Post{}, domain.ErrNotFound
	}
	return p, nil
}

func (f *fakeService) ListChannels(context.Context) ([]domain.Channel, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]domain.Channel, 0, len(f.channels))
	for _, c := range f.channels {
		out = append(out, c)
	}
	return out, nil
}

func (f *fakeService) GetChannel(_ context.Context, id int64) (domain.Channel, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.channels[id]
	if !ok {
		return domain.Channel{}, domain.ErrNotFound
	}
	return c, nil
}

func (f *fakeService) SetChannelTimezone(_ context.Context, id int64, tz string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.channels[id]
	if !ok {
		return domain.ErrNotFound
	}
	c.Timezone = tz
	f.channels[id] = c
	return nil
}

func (f *fakeService) DisconnectChannel(_ context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.channels[id]
	if !ok {
		return domain.ErrNotFound
	}
	c.Status = domain.ChannelDisconnected
	f.channels[id] = c
	return nil
}

func (f *fakeService) UploadMedia(context.Context, io.Reader, string) (domain.Media, error) {
	return domain.Media{ID: 1}, nil
}

func (f *fakeService) ImportMediaFromURL(_ context.Context, rawURL string) (domain.Media, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.importURLs = append(f.importURLs, rawURL)
	return domain.Media{ID: 7, Mime: "image/jpeg", SourceURL: rawURL}, nil
}

func (f *fakeService) GetMedia(_ context.Context, id int64) (domain.Media, error) {
	return domain.Media{ID: id}, nil
}

func (f *fakeService) OpenMedia(_ context.Context, id int64) (io.ReadCloser, domain.Media, error) {
	return io.NopCloser(strings.NewReader("")), domain.Media{ID: id}, nil
}

func (f *fakeService) GetQueue(_ context.Context, channelID int64) ([]domain.QueueSlot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]domain.QueueSlot(nil), f.queue[channelID]...), nil
}

func (f *fakeService) SetQueue(_ context.Context, channelID int64, slots []domain.QueueSlot) ([]domain.QueueSlot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue[channelID] = append([]domain.QueueSlot(nil), slots...)
	return slots, nil
}

func (f *fakeService) NextFreeSlot(_ context.Context, _ int64) (time.Time, error) {
	return time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC), nil
}

func (f *fakeService) ListLabels(context.Context) ([]domain.Label, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]domain.Label(nil), f.labels...), nil
}

func (f *fakeService) CreateLabel(context.Context, string, string) (domain.Label, error) {
	return domain.Label{ID: 1}, nil
}

func (f *fakeService) UpdateLabel(_ context.Context, id int64, name, color string) (domain.Label, error) {
	return domain.Label{ID: id, Name: name, Color: color}, nil
}

func (f *fakeService) DeleteLabel(context.Context, int64) error { return nil }

func (f *fakeService) ListWebhooks(context.Context) ([]domain.Webhook, error) { return nil, nil }

func (f *fakeService) CreateWebhook(_ context.Context, in core.CreateWebhookInput) (domain.Webhook, string, error) {
	return domain.Webhook{ID: 1, URL: in.URL}, "secret", nil
}

func (f *fakeService) UpdateWebhook(_ context.Context, id int64, url string, events []string, active bool) (domain.Webhook, error) {
	return domain.Webhook{ID: id, URL: url, Events: events, Active: active}, nil
}

func (f *fakeService) DeleteWebhook(context.Context, int64) error { return nil }

func (f *fakeService) CreateToken(context.Context, string) (domain.APIToken, string, error) {
	return domain.APIToken{ID: 1}, "lzp_created", nil
}

func (f *fakeService) ListTokens(context.Context) ([]domain.APIToken, error) { return nil, nil }

func (f *fakeService) RevokeToken(context.Context, int64) error { return nil }

func (f *fakeService) GetSetting(_ context.Context, key string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	value, ok := f.settings[key]
	return value, ok, nil
}

func (f *fakeService) SetSetting(_ context.Context, key, value string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settings[key] = value
	return nil
}

func (f *fakeService) ApprovePost(_ context.Context, id int64) (domain.Post, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.posts[id]
	if !ok {
		return domain.Post{}, domain.ErrNotFound
	}
	if p.Status != domain.PostPendingReview {
		return domain.Post{}, domain.ErrConflict
	}
	p.Status = domain.PostScheduled
	f.posts[id] = p
	return p, nil
}

func (f *fakeService) RejectPost(_ context.Context, id int64, note string) (domain.Post, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.posts[id]
	if !ok {
		return domain.Post{}, domain.ErrNotFound
	}
	if p.Status != domain.PostPendingReview {
		return domain.Post{}, domain.ErrConflict
	}
	p.Status = domain.PostRejected
	for i := range p.Targets {
		p.Targets[i].Status = domain.TargetPending
		p.Targets[i].NextAttemptAt = nil
	}
	_ = note
	f.posts[id] = p
	return p, nil
}
