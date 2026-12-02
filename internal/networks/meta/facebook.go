package meta

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spacingmind/lazypost/internal/networks"
)

// FacebookPublisher publishes text and photos to Facebook Pages. It is built
// from a Client via NewFacebookPublisher and implements networks.Publisher.
type FacebookPublisher struct {
	client *Client
}

var _ networks.Publisher = (*FacebookPublisher)(nil)

// NewFacebookPublisher returns the Facebook Page publisher for a Client.
func NewFacebookPublisher(c *Client) *FacebookPublisher {
	return &FacebookPublisher{client: c}
}

// fbState is the resumable state Facebook publishing keeps between attempts:
// ids of photos already uploaded (unpublished), so a retry never re-uploads.
type fbState struct {
	PhotoIDs []string `json:"photo_ids,omitempty"`
}

// parseFBState decodes req.State. Empty or null state yields no photo ids.
func parseFBState(raw json.RawMessage) ([]string, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	var s fbState
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, err
	}
	return s.PhotoIDs, nil
}

// fbStateBytes encodes uploaded photo ids as resume state.
func fbStateBytes(ids []string) json.RawMessage {
	if len(ids) == 0 {
		return nil
	}
	b, err := json.Marshal(fbState{PhotoIDs: ids})
	if err != nil {
		return nil
	}
	return b
}

// fbWithState attaches resume state to an error when photos were uploaded.
func fbWithState(err error, ids []string) error {
	raw := fbStateBytes(ids)
	if raw == nil {
		return err
	}
	var ne *networks.Error
	if errors.As(err, &ne) {
		ne.State = raw
	}
	return err
}

// Publish posts req to the channel's Page. Text-only posts go straight to
// /{page}/feed. A single image is posted as a published photo with the text
// as its caption. Multiple images are uploaded as unpublished photos and
// attached to one feed post; photo ids from req.State are reused on retry.
func (p *FacebookPublisher) Publish(ctx context.Context, req networks.PublishRequest) (networks.PublishResult, error) {
	c := p.client
	var result networks.PublishResult

	access := strings.TrimSpace(req.Tokens.Access)
	if access == "" {
		return result, &networks.Error{Kind: networks.KindAuthRevoked, Msg: "Meta access token is missing"}
	}
	pageID := strings.TrimSpace(req.Channel.ExternalID)
	if pageID == "" {
		return result, &networks.Error{Kind: networks.KindPermanent, Msg: "channel has no Facebook Page id"}
	}

	uploaded, err := parseFBState(req.State)
	if err != nil {
		return result, &networks.Error{Kind: networks.KindPermanent, Msg: "invalid Facebook publish state", Err: err}
	}
	// Never mutate the caller's backing array.
	photoIDs := append([]string(nil), uploaded...)

	if len(req.Media) == 0 {
		if strings.TrimSpace(req.Text) == "" {
			return result, &networks.Error{Kind: networks.KindPermanent, Msg: "post has no text and no media"}
		}
		postID, nerr := c.createFeedPost(ctx, access, pageID, req.Text, nil)
		if nerr != nil {
			return result, nerr
		}
		result.ExternalID = postID
		result.URL = fbPostURL(postID)
		return result, nil
	}

	if len(req.Media) == 1 && len(photoIDs) == 0 {
		postID, nerr := c.publishPhotoWithCaption(ctx, access, pageID, req.Media[0], req.Text)
		if nerr != nil {
			return result, nerr
		}
		result.ExternalID = postID
		result.URL = fbPostURL(postID)
		return result, nil
	}

	// Reuse ids from a previous attempt; upload only the remaining photos.
	for i := len(photoIDs); i < len(req.Media); i++ {
		id, nerr := c.uploadUnpublishedPhoto(ctx, access, pageID, req.Media[i])
		if nerr != nil {
			return result, fbWithState(nerr, photoIDs)
		}
		photoIDs = append(photoIDs, id)
	}

	postID, nerr := c.createFeedPost(ctx, access, pageID, req.Text, photoIDs)
	if nerr != nil {
		return result, fbWithState(nerr, photoIDs)
	}
	result.ExternalID = postID
	result.URL = fbPostURL(postID)
	return result, nil
}

// fbPostURL is the permalink of a Page post.
func fbPostURL(postID string) string {
	return "https://www.facebook.com/" + url.PathEscape(postID)
}

// attachedMedia marshals uploaded photo ids as the attached_media parameter.
func attachedMedia(photoIDs []string) (string, error) {
	items := make([]map[string]string, 0, len(photoIDs))
	for _, id := range photoIDs {
		items = append(items, map[string]string{"media_fbid": id})
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// createFeedPost posts to /{page}/feed, attaching uploaded photos when present.
func (c *Client) createFeedPost(ctx context.Context, access, pageID, text string, photoIDs []string) (string, *networks.Error) {
	form := url.Values{}
	if strings.TrimSpace(text) != "" {
		form.Set("message", text)
	}
	if len(photoIDs) > 0 {
		attached, err := attachedMedia(photoIDs)
		if err != nil {
			return "", &networks.Error{Kind: networks.KindPermanent, Msg: "building Facebook post failed", Err: err}
		}
		form.Set("attached_media", attached)
	}
	body, nerr := c.graphPostForm(ctx, access, "/"+url.PathEscape(pageID)+"/feed", form)
	if nerr != nil {
		return "", nerr
	}
	var r idResponse
	if err := decodeJSON(body, &r); err != nil {
		return "", &networks.Error{Kind: networks.KindTransient, Msg: "decoding Facebook post response failed", Err: err}
	}
	if r.postID() == "" {
		return "", &networks.Error{Kind: networks.KindTransient, Msg: "Facebook post response returned no id"}
	}
	return r.postID(), nil
}

// uploadUnpublishedPhoto uploads one image to /{page}/photos without
// publishing it: by its public URL when available, else as a multipart file.
func (c *Client) uploadUnpublishedPhoto(ctx context.Context, access, pageID string, item networks.MediaItem) (string, *networks.Error) {
	if u := strings.TrimSpace(item.PublicURL); u != "" {
		form := url.Values{}
		form.Set("url", u)
		form.Set("published", "false")
		body, nerr := c.graphPostForm(ctx, access, "/"+url.PathEscape(pageID)+"/photos", form)
		if nerr != nil {
			return "", nerr
		}
		return bodyID(body)
	}
	body, nerr := c.postPhotoFile(ctx, access, pageID, item, false, "")
	if nerr != nil {
		return "", nerr
	}
	return bodyID(body)
}

// publishPhotoWithCaption posts a single image as a published photo with the
// text as its caption, and returns the resulting feed post id.
func (c *Client) publishPhotoWithCaption(ctx context.Context, access, pageID string, item networks.MediaItem, caption string) (string, *networks.Error) {
	var body []byte
	var nerr *networks.Error
	if u := strings.TrimSpace(item.PublicURL); u != "" {
		form := url.Values{}
		form.Set("url", u)
		form.Set("published", "true")
		if strings.TrimSpace(caption) != "" {
			form.Set("caption", caption)
		}
		body, nerr = c.graphPostForm(ctx, access, "/"+url.PathEscape(pageID)+"/photos", form)
	} else {
		body, nerr = c.postPhotoFile(ctx, access, pageID, item, true, caption)
	}
	if nerr != nil {
		return "", nerr
	}
	var r idResponse
	if err := decodeJSON(body, &r); err != nil {
		return "", &networks.Error{Kind: networks.KindTransient, Msg: "decoding Facebook photo response failed", Err: err}
	}
	if r.postID() == "" {
		return "", &networks.Error{Kind: networks.KindTransient, Msg: "Facebook photo response returned no id"}
	}
	return r.postID(), nil
}

// postPhotoFile uploads a local file to /{page}/photos as the "source"
// multipart part, published or not, with an optional caption.
func (c *Client) postPhotoFile(ctx context.Context, access, pageID string, item networks.MediaItem, published bool, caption string) ([]byte, *networks.Error) {
	f, err := os.Open(item.LocalPath) //nolint:gosec // path comes from lazypost's own media store, not user input
	if err != nil {
		return nil, &networks.Error{Kind: networks.KindPermanent, Msg: "opening media file failed", Err: err}
	}
	defer func() { _ = f.Close() }()

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("source", filepath.Base(item.LocalPath))
	if err != nil {
		return nil, &networks.Error{Kind: networks.KindTransient, Msg: "building photo upload failed", Err: err}
	}
	if _, err := io.Copy(part, f); err != nil {
		return nil, &networks.Error{Kind: networks.KindPermanent, Msg: "reading media file failed", Err: err}
	}
	if err := mw.WriteField("published", strconv.FormatBool(published)); err != nil {
		return nil, &networks.Error{Kind: networks.KindTransient, Msg: "building photo upload failed", Err: err}
	}
	if caption != "" {
		if err := mw.WriteField("caption", caption); err != nil {
			return nil, &networks.Error{Kind: networks.KindTransient, Msg: "building photo upload failed", Err: err}
		}
	}
	if err := mw.WriteField("access_token", access); err != nil {
		return nil, &networks.Error{Kind: networks.KindTransient, Msg: "building photo upload failed", Err: err}
	}
	if proof := c.proof(access); proof != "" {
		if err := mw.WriteField("appsecret_proof", proof); err != nil {
			return nil, &networks.Error{Kind: networks.KindTransient, Msg: "building photo upload failed", Err: err}
		}
	}
	if err := mw.Close(); err != nil {
		return nil, &networks.Error{Kind: networks.KindTransient, Msg: "building photo upload failed", Err: err}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.graphURL("/"+url.PathEscape(pageID)+"/photos"), &buf)
	if err != nil {
		return nil, &networks.Error{Kind: networks.KindTransient, Msg: "building photo upload request failed", Err: err}
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	return c.graphDo(req, access, c.appSecret)
}
