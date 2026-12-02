package api

import (
	"context"
	"io"
	"time"

	"github.com/spacingmind/lazypost/internal/core"
	"github.com/spacingmind/lazypost/internal/domain"
)

// fakeService embeds the interface so tests only implement the calls they use.
type fakeService struct {
	core.Service

	authenticateFn  func(context.Context, string) (domain.APIToken, error)
	listChannelsFn  func(context.Context) ([]domain.Channel, error)
	getChannelFn    func(context.Context, int64) (domain.Channel, error)
	createPostFn    func(context.Context, core.CreatePostInput) (domain.Post, error)
	updatePostFn    func(context.Context, int64, core.UpdatePostInput) (domain.Post, error)
	getPostFn       func(context.Context, int64) (domain.Post, error)
	listPostsFn     func(context.Context, core.ListPostsFilter) (core.PostPage, error)
	deletePostFn    func(context.Context, int64) error
	cancelPostFn    func(context.Context, int64) (domain.Post, error)
	retryPostFn     func(context.Context, int64) (domain.Post, error)
	getSettingFn    func(context.Context, string) (string, bool, error)
	approvePostFn   func(context.Context, int64) (domain.Post, error)
	rejectPostFn    func(context.Context, int64, string) (domain.Post, error)
	uploadMediaFn   func(context.Context, io.Reader, string) (domain.Media, error)
	importMediaFn   func(context.Context, string) (domain.Media, error)
	getMediaFn      func(context.Context, int64) (domain.Media, error)
	getQueueFn      func(context.Context, int64) ([]domain.QueueSlot, error)
	setQueueFn      func(context.Context, int64, []domain.QueueSlot) ([]domain.QueueSlot, error)
	nextSlotFn      func(context.Context, int64) (time.Time, error)
	listLabelsFn    func(context.Context) ([]domain.Label, error)
	createLabelFn   func(context.Context, string, string) (domain.Label, error)
	updateLabelFn   func(context.Context, int64, string, string) (domain.Label, error)
	deleteLabelFn   func(context.Context, int64) error
	listWebhooksFn  func(context.Context) ([]domain.Webhook, error)
	createWebhookFn func(context.Context, core.CreateWebhookInput) (domain.Webhook, string, error)
	updateWebhookFn func(context.Context, int64, string, []string, bool) (domain.Webhook, error)
	deleteWebhookFn func(context.Context, int64) error
}

func (f *fakeService) AuthenticateToken(ctx context.Context, plaintext string) (domain.APIToken, error) {
	if f.authenticateFn != nil {
		return f.authenticateFn(ctx, plaintext)
	}
	return domain.APIToken{ID: 1, Prefix: "lzp_test"}, nil
}

func (f *fakeService) ListChannels(ctx context.Context) ([]domain.Channel, error) {
	if f.listChannelsFn != nil {
		return f.listChannelsFn(ctx)
	}
	return nil, nil
}

func (f *fakeService) GetChannel(ctx context.Context, id int64) (domain.Channel, error) {
	if f.getChannelFn != nil {
		return f.getChannelFn(ctx, id)
	}
	return domain.Channel{}, nil
}

func (f *fakeService) CreatePost(ctx context.Context, in core.CreatePostInput) (domain.Post, error) {
	if f.createPostFn != nil {
		return f.createPostFn(ctx, in)
	}
	return domain.Post{}, nil
}

func (f *fakeService) UpdatePost(ctx context.Context, id int64, in core.UpdatePostInput) (domain.Post, error) {
	if f.updatePostFn != nil {
		return f.updatePostFn(ctx, id, in)
	}
	return domain.Post{}, nil
}

func (f *fakeService) GetPost(ctx context.Context, id int64) (domain.Post, error) {
	if f.getPostFn != nil {
		return f.getPostFn(ctx, id)
	}
	return domain.Post{}, nil
}

func (f *fakeService) ListPosts(ctx context.Context, filter core.ListPostsFilter) (core.PostPage, error) {
	if f.listPostsFn != nil {
		return f.listPostsFn(ctx, filter)
	}
	return core.PostPage{}, nil
}

func (f *fakeService) DeletePost(ctx context.Context, id int64) error {
	if f.deletePostFn != nil {
		return f.deletePostFn(ctx, id)
	}
	return nil
}

func (f *fakeService) CancelPost(ctx context.Context, id int64) (domain.Post, error) {
	if f.cancelPostFn != nil {
		return f.cancelPostFn(ctx, id)
	}
	return domain.Post{}, nil
}

func (f *fakeService) RetryFailedTargets(ctx context.Context, id int64) (domain.Post, error) {
	if f.retryPostFn != nil {
		return f.retryPostFn(ctx, id)
	}
	return domain.Post{}, nil
}

func (f *fakeService) GetSetting(ctx context.Context, key string) (string, bool, error) {
	if f.getSettingFn != nil {
		return f.getSettingFn(ctx, key)
	}
	return "", false, nil
}

func (f *fakeService) ApprovePost(ctx context.Context, id int64) (domain.Post, error) {
	if f.approvePostFn != nil {
		return f.approvePostFn(ctx, id)
	}
	return domain.Post{}, nil
}

func (f *fakeService) RejectPost(ctx context.Context, id int64, note string) (domain.Post, error) {
	if f.rejectPostFn != nil {
		return f.rejectPostFn(ctx, id, note)
	}
	return domain.Post{}, nil
}

func (f *fakeService) UploadMedia(ctx context.Context, r io.Reader, filename string) (domain.Media, error) {
	if f.uploadMediaFn != nil {
		return f.uploadMediaFn(ctx, r, filename)
	}
	return domain.Media{}, nil
}

func (f *fakeService) ImportMediaFromURL(ctx context.Context, rawURL string) (domain.Media, error) {
	if f.importMediaFn != nil {
		return f.importMediaFn(ctx, rawURL)
	}
	return domain.Media{}, nil
}

func (f *fakeService) GetMedia(ctx context.Context, id int64) (domain.Media, error) {
	if f.getMediaFn != nil {
		return f.getMediaFn(ctx, id)
	}
	return domain.Media{}, nil
}

func (f *fakeService) GetQueue(ctx context.Context, channelID int64) ([]domain.QueueSlot, error) {
	if f.getQueueFn != nil {
		return f.getQueueFn(ctx, channelID)
	}
	return nil, nil
}

func (f *fakeService) SetQueue(ctx context.Context, channelID int64, slots []domain.QueueSlot) ([]domain.QueueSlot, error) {
	if f.setQueueFn != nil {
		return f.setQueueFn(ctx, channelID, slots)
	}
	return slots, nil
}

func (f *fakeService) NextFreeSlot(ctx context.Context, channelID int64) (time.Time, error) {
	if f.nextSlotFn != nil {
		return f.nextSlotFn(ctx, channelID)
	}
	return time.Time{}, nil
}

func (f *fakeService) ListLabels(ctx context.Context) ([]domain.Label, error) {
	if f.listLabelsFn != nil {
		return f.listLabelsFn(ctx)
	}
	return nil, nil
}

func (f *fakeService) CreateLabel(ctx context.Context, name, color string) (domain.Label, error) {
	if f.createLabelFn != nil {
		return f.createLabelFn(ctx, name, color)
	}
	return domain.Label{}, nil
}

func (f *fakeService) UpdateLabel(ctx context.Context, id int64, name, color string) (domain.Label, error) {
	if f.updateLabelFn != nil {
		return f.updateLabelFn(ctx, id, name, color)
	}
	return domain.Label{}, nil
}

func (f *fakeService) DeleteLabel(ctx context.Context, id int64) error {
	if f.deleteLabelFn != nil {
		return f.deleteLabelFn(ctx, id)
	}
	return nil
}

func (f *fakeService) ListWebhooks(ctx context.Context) ([]domain.Webhook, error) {
	if f.listWebhooksFn != nil {
		return f.listWebhooksFn(ctx)
	}
	return nil, nil
}

func (f *fakeService) CreateWebhook(ctx context.Context, in core.CreateWebhookInput) (domain.Webhook, string, error) {
	if f.createWebhookFn != nil {
		return f.createWebhookFn(ctx, in)
	}
	return domain.Webhook{}, "", nil
}

func (f *fakeService) UpdateWebhook(ctx context.Context, id int64, url string, events []string, active bool) (domain.Webhook, error) {
	if f.updateWebhookFn != nil {
		return f.updateWebhookFn(ctx, id, url, events, active)
	}
	return domain.Webhook{}, nil
}

func (f *fakeService) DeleteWebhook(ctx context.Context, id int64) error {
	if f.deleteWebhookFn != nil {
		return f.deleteWebhookFn(ctx, id)
	}
	return nil
}
